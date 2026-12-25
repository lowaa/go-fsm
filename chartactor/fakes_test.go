package chartactor

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
)

// The test machine. Every event it handles takes a transition, internal
// ones included, so each commits, and the store's log is the order the
// machine saw them in.

type st int

const (
	root st = iota + 1
	idle
	busy
)

type kind int

const (
	kNote         kind = iota + 1 // log arg
	kAsk                          // reply "re:"+arg, or errAsk when arg is "boom"
	kBegin                        // idle -> busy, deferring the call; job names scoped work
	kFinish                       // busy -> idle, answering the deferred call with arg; job names cleanup
	kQuit                         // busy -> idle: Config.Abandoned's event
	kFail                         // no transition: ErrUnhandled
	kSpawn                        // w.Go a job
	kArm                          // w.After(d, tick arg)
	kTick                         // log "tick:"+arg
	kRelay                        // the runner Posts note arg, from the actor's goroutine; after a block if job is set
	kChain                        // log arg, and raise note arg+"+"
	kBlock                        // the runner blocks until the test lets it go
	kPair                         // log arg, and raise notes arg+"1" and arg+"2"
	kFailThenNote                 // raise a kFail, then note arg+"+"
)

type event struct {
	k   kind
	id  CallID
	arg string
	job string
	d   time.Duration
}

func (e event) Kind() kind { return e.k }

func note(arg string) event { return event{k: kNote, arg: arg} }

func callOf(k kind, arg string) func(CallID) event {
	return func(id CallID) event { return event{k: k, id: id, arg: arg} }
}

type tctx struct {
	log          []string
	pending      CallID
	raiseOnStart bool
}

func (c *tctx) Clone() *tctx {
	d := *c
	d.log = slices.Clone(c.log)
	return &d
}

// The effects. The actor routes replyFx and deferFx itself; the fake runner
// does the rest.
type (
	replyFx struct {
		id    CallID
		value any
		err   error
	}
	deferFx struct{ id CallID }
	jobFx   struct {
		how   jobKind
		scope st
		name  string
	}
	afterFx struct {
		d  time.Duration
		ev event
	}
	postFx  struct{ ev event }
	blockFx struct{}
)

func (r replyFx) Reply() (CallID, any, error) { return r.id, r.value, r.err }
func (d deferFx) Defer() CallID               { return d.id }

type jobKind int

const (
	goJob jobKind = iota + 1
	scopedJobKind
	afterScopeJob
)

var errAsk = errors.New("ask failed")

type (
	actorT = Actor[st, kind, event, *tctx, any]
	workT  = Work[st, event, *tctx]
	stepT  = Step[st, event, *tctx]
	config = Config[st, kind, event, *tctx, any]
	action = statechart.Action[st, event, *tctx, any]
	outT   = statechart.Out[st, event, any]
	trans  = statechart.TransitionSpec[st, kind, event, *tctx, any]
)

func do(name string, fn func(c *tctx, ev event, o outT)) []action {
	return []action{{Name: name, Fn: func(_ context.Context, c *tctx, ev event, o outT) { fn(c, ev, o) }}}
}

func internal(k kind, name string, fn func(c *tctx, ev event, o outT)) trans {
	return trans{From: root, On: k, Type: statechart.Internal, Do: do(name, fn)}
}

func logArg(c *tctx, ev event, _ outT) { c.log = append(c.log, ev.arg) }

func definition(t *testing.T) *statechart.Definition[st, kind, event, *tctx, any] {
	t.Helper()
	def, err := statechart.Define(&statechart.Spec[st, kind, event, *tctx, any]{
		Root: root,
		States: []statechart.StateSpec[st, event, *tctx, any]{
			{ID: root, Type: statechart.Composite, Initial: idle},
			{ID: idle, Parent: root, Entry: do("maybe raise", func(c *tctx, _ event, o outT) {
				if c.raiseOnStart {
					c.raiseOnStart = false
					o.Raise(event{k: kFail})
				}
			})},
			{
				ID: busy, Parent: root,
				Entry: do("start work", func(_ *tctx, ev event, o outT) {
					if ev.job != "" {
						o.Emit(jobFx{how: scopedJobKind, scope: busy, name: ev.job})
					}
				}),
				Exit: do("clean up", func(_ *tctx, ev event, o outT) {
					if ev.job != "" {
						o.Emit(jobFx{how: afterScopeJob, scope: busy, name: ev.job})
					}
				}),
			},
		},
		Transitions: []trans{
			internal(kNote, "log", logArg),
			internal(kAsk, "answer", func(_ *tctx, ev event, o outT) {
				if ev.arg == "boom" {
					o.Emit(replyFx{id: ev.id, err: errAsk})
					return
				}
				o.Emit(replyFx{id: ev.id, value: "re:" + ev.arg})
				if ev.arg == "then block" { // an effect after the reply, which blocks the Runner
					o.Emit(blockFx{})
				}
			}),
			{From: idle, On: kBegin, To: busy, Do: do("defer", func(c *tctx, ev event, o outT) {
				c.pending = ev.id
				o.Emit(deferFx{id: ev.id})
			})},
			{From: busy, On: kFinish, To: idle, Do: do("reply", func(c *tctx, ev event, o outT) {
				o.Emit(replyFx{id: c.pending, value: ev.arg})
				c.pending = 0
			})},
			{From: busy, On: kQuit, To: idle, Do: do("unwind", func(c *tctx, ev event, _ outT) {
				c.log = append(c.log, fmt.Sprintf("quit:%d", ev.id))
				c.pending = 0
			})},
			internal(kSpawn, "spawn", func(_ *tctx, ev event, o outT) { o.Emit(jobFx{how: goJob, name: ev.job}) }),
			internal(kArm, "arm", func(_ *tctx, ev event, o outT) {
				o.Emit(afterFx{d: ev.d, ev: event{k: kTick, arg: ev.arg}})
			}),
			internal(kTick, "tick", func(c *tctx, ev event, _ outT) { c.log = append(c.log, "tick:"+ev.arg) }),
			internal(kRelay, "relay", func(_ *tctx, ev event, o outT) {
				if ev.job != "" {
					o.Emit(blockFx{})
				}
				o.Emit(postFx{ev: note(ev.arg)})
			}),
			internal(kChain, "chain", func(c *tctx, ev event, o outT) {
				logArg(c, ev, o)
				o.Raise(note(ev.arg + "+"))
			}),
			internal(kPair, "pair", func(c *tctx, ev event, o outT) {
				logArg(c, ev, o)
				o.Raise(note(ev.arg + "1"))
				o.Raise(note(ev.arg + "2"))
			}),
			internal(kFailThenNote, "fail then note", func(_ *tctx, ev event, o outT) {
				o.Raise(event{k: kFail})
				o.Raise(note(ev.arg + "+"))
			}),
			internal(kBlock, "block", func(_ *tctx, _ event, o outT) { o.Emit(blockFx{}) }),
		},
	})
	require.NoError(t, err)
	return def
}

var errRefused = errors.New("refused")

// fakeStore is the commit hook: it logs each committed event's arg, and
// refuses the next commits of an arg when told to.
type fakeStore struct {
	mu        sync.Mutex
	committed []string
	refuse    map[string]int
	// onRefuse, if set, runs as a commit is refused, on the actor.
	onRefuse func()
	// onCommit, if set, runs as each commit begins, on the actor.
	onCommit func(arg string)
}

func (s *fakeStore) commit(_ context.Context, c *statechart.Commit[st, event, *tctx]) error {
	if s.onCommit != nil {
		s.onCommit(c.Event.arg)
	}
	s.mu.Lock()
	arg := c.Event.arg
	if s.refuse[arg] > 0 {
		s.refuse[arg]--
		hook := s.onRefuse
		s.mu.Unlock()
		if hook != nil {
			hook()
		}
		return errRefused
	}
	defer s.mu.Unlock()
	// Events with no arg, such as a block, aren't what the tests are about.
	if arg != "" {
		s.committed = append(s.committed, arg)
	}
	return nil
}

func (s *fakeStore) refuseNext(arg string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse[arg] += n
}

func (s *fakeStore) log() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.committed)
}

// job is one piece of work a fake runner started. It hands itself to the
// test, and ends when the test finishes it or, unless stubborn, when its
// context is done.
type job struct {
	runner   *fakeRunner
	name     string
	ctx      context.Context
	finish   chan outcome
	returned chan struct{}
	stubborn bool
}

type outcome struct {
	ev event
	ok bool
}

func (j *job) succeed(ev event) { j.finish <- outcome{ev: ev, ok: true} }
func (j *job) end()             { j.finish <- outcome{} }

func (j *job) run(ctx context.Context) (event, bool) {
	defer close(j.returned)
	defer j.runner.record("return " + j.name)
	done := ctx.Done()
	if j.stubborn {
		done = nil
	}
	select {
	case o := <-j.finish:
		return o.ev, o.ok
	case <-done:
		return event{}, false
	case <-j.runner.release:
		return event{}, false
	}
}

// fakeRunner does the effects the actor hands it. Jobs whose name starts with
// "stubborn" ignore their context until the test finishes them.
type fakeRunner struct {
	// history is when each job started and returned, as it happened.
	mu      sync.Mutex
	hist    []string
	jobs    chan *job
	blocked chan struct{}
	unblock chan struct{}
	// release ends every job and block, so a failed test doesn't hang
	// waiting for them.
	release chan struct{}
	actor   *actorT
	posted  chan error
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{
		jobs:    make(chan *job, 64),
		blocked: make(chan struct{}, 16), unblock: make(chan struct{}), release: make(chan struct{}),
		posted: make(chan error, 16),
	}
}

func (r *fakeRunner) Run(ctx context.Context, f any, s *stepT) {
	w := s.Work
	switch f := f.(type) {
	case jobFx:
		r.start(f, w)
	case afterFx:
		w.After(f.d, f.ev)
	case postFx:
		r.posted <- r.actor.Post(ctx, f.ev)
	case blockFx:
		r.blocked <- struct{}{}
		select {
		case <-r.unblock:
		case <-r.release:
		}
	}
}

func (r *fakeRunner) record(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hist = append(r.hist, s)
}

func (r *fakeRunner) history() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.hist)
}

func (r *fakeRunner) start(f jobFx, w *workT) {
	fn := func(ctx context.Context) (event, bool) {
		r.record("start " + f.name)
		j := &job{
			runner: r, name: f.name, ctx: ctx, finish: make(chan outcome, 1), returned: make(chan struct{}),
			stubborn: strings.HasPrefix(f.name, "stubborn"),
		}
		r.jobs <- j
		return j.run(ctx)
	}
	switch f.how {
	case goJob:
		w.Go(fn)
	case scopedJobKind:
		w.GoScoped(f.scope, fn)
	case afterScopeJob:
		w.AfterScope([]st{f.scope}, fn)
	}
}

// status is what AfterEvent copied, for the test to read without queuing,
// and what it was told of the event.
type status struct {
	config []st
	log    []string
	ev     event
	err    error
	held   bool
	start  bool
	// unprocessed is Handled's.
	unprocessed []event
}

type reported struct {
	ev  event
	err error
}

// rig is an actor running against the fakes. Each event the actor handles
// is published on published, so the test always knows where the actor is
// without waiting for time to pass.
type rig struct {
	t *testing.T
	a *actorT
	// randomIDs keeps the actor's random CallIDs. Otherwise they start at 1,
	// so a test can name them.
	randomIDs bool
	clock     *fakeClock
	runner    *fakeRunner
	store     *fakeStore
	published chan status
	errs      chan reported
	runDone   chan error
	ran       bool

	latestMu sync.Mutex
	latest   status

	// after, if set before run, runs at the end of AfterEvent, on the actor.
	after func(ctx context.Context, v statechart.View[st], c *tctx, w *workT)
	// actorG is the actor's goroutine, as AfterEvent last saw it.
	actorG atomic.Int64
}

type option func(*rig, *config, *tctx)

func withRetry(d time.Duration) option {
	return func(_ *rig, c *config, _ *tctx) { c.Retry = &RetryPolicy{After: d} }
}

func withMailbox(n int) option { return func(_ *rig, c *config, _ *tctx) { c.Mailbox = n } }

func withAbandoned(fn func(CallID) (event, bool)) option {
	return func(_ *rig, c *config, _ *tctx) { c.Abandoned = fn }
}

func quitOnAbandon(id CallID) (event, bool) { return event{k: kQuit, id: id}, true }

// newRig makes the actor, but doesn't Run it: run does. The cleanup closes it
// and checks that nothing it started is left.
func newRig(t *testing.T, opts ...option) *rig {
	t.Helper()
	r := &rig{
		t: t, clock: &fakeClock{}, runner: newFakeRunner(),
		store:     &fakeStore{refuse: map[string]int{}},
		published: make(chan status, 1024), errs: make(chan reported, 64),
		runDone: make(chan error, 1),
	}
	c := &tctx{}
	cfg := &config{
		Start: note("start"), Runner: r.runner, Clock: r.clock,
		OnError:    func(ev event, err error) { r.errs <- reported{ev: ev, err: err} },
		AfterEvent: r.afterEvent,
	}
	for _, o := range opts {
		o(r, cfg, c)
	}
	if cfg.Machine == nil {
		m := definition(t).New(c, nil)
		m.OnCommit(r.store.commit)
		cfg.Machine = m
	}
	r.a = New(cfg)
	if !r.randomIDs {
		r.a.calls.last = 0
	}
	r.runner.actor = r.a
	t.Cleanup(r.checkClean)
	return r
}

func (r *rig) afterEvent(ctx context.Context, h *Handled[st, event, *tctx]) {
	r.actorG.Store(goroutineID())
	v, c, w := h.View, h.Ctx, h.Work
	s := status{config: v.Configuration(), log: slices.Clone(c.log), ev: h.Event, err: h.Err, held: h.Held, start: h.Start, unprocessed: h.Unprocessed}
	r.latestMu.Lock()
	r.latest = s
	r.latestMu.Unlock()
	if r.after != nil {
		r.after(ctx, v, c, w)
	}
	r.published <- s
}

// goroutineID is the calling goroutine's number, from its stack trace's
// first line, "goroutine N [running]:". Go doesn't expose it otherwise: only
// a test asking "is this the actor's goroutine?" needs it.
func goroutineID() int64 {
	buf := make([]byte, 64)
	buf = buf[:runtime.Stack(buf, false)]
	fields := strings.Fields(string(buf))
	id, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		panic(err)
	}
	return id
}

func (r *rig) status() status {
	r.latestMu.Lock()
	defer r.latestMu.Unlock()
	return r.latest
}

// run starts the actor, and waits for the Start's publish.
func (r *rig) run() *rig {
	r.t.Helper()
	r.ran = true
	go func() { r.runDone <- r.a.Run(context.Background()) }()
	r.next()
	return r
}

// checkClean is the leak check every test ends with: Close, then nothing the
// actor started is still running or armed.
func (r *rig) checkClean() {
	if r.t.Failed() {
		close(r.runner.release)
	}
	ctx, cancel := context.WithTimeout(context.Background(), failAfter)
	defer cancel()
	assert.NoError(r.t, r.a.Close(ctx), "close")
	recv(r.t, r.a.Done(), "Done")
	assert.Zero(r.t, r.a.work.count(), "goroutines the actor tracks")
	assert.Empty(r.t, r.clock.Pending(), "timers left armed")
	r.a.work.mu.Lock()
	assert.Empty(r.t, r.a.work.scopes, "scoped work left")
	r.a.work.mu.Unlock()
	if r.ran {
		assert.NoError(r.t, recv(r.t, r.runDone, "end of Run"))
	}
}

// close is Close with failAfter as its bound, so a regression that leaves
// something running fails the test instead of hanging it.
func (r *rig) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), failAfter)
	defer cancel()
	return r.a.Close(ctx)
}

// failAfter bounds every wait in these tests. It's never what a test
// synchronises on, which is always a channel: it only turns a broken
// scenario, whose awaited message never comes, into a failure, not a hang.
const failAfter = 10 * time.Second

func recv[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(failAfter):
		t.Fatalf("no %s within %v: the scenario is stuck", what, failAfter)
		var zero T
		return zero
	}
}

// none checks nothing is waiting on ch now.
func none[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("unexpected %s: %v", what, v)
	default:
	}
}

// next is the actor's next publish: it has handled one more event.
func (r *rig) next() status {
	r.t.Helper()
	return recv(r.t, r.published, "publish")
}

func (r *rig) post(ev event) {
	r.t.Helper()
	require.NoError(r.t, r.a.Post(context.Background(), ev))
}

// sync waits until the actor has handled everything queued before it.
func (r *rig) sync() {
	r.t.Helper()
	require.NoError(r.t, r.a.Inspect(context.Background(), func(statechart.View[st], *tctx) {}))
}

type callResult struct {
	value any
	err   error
}

// call is a Call whose event is queued when it returns, so the order of the
// test's events is the order it wrote them in. It waits for the reply on a
// goroutine of its own, and returns where the result will be.
func (r *rig) call(ctx context.Context, build func(CallID) event, opts ...PostOption) <-chan callResult {
	r.t.Helper()
	q, err := r.a.send(ctx, build, opts)
	require.NoError(r.t, err)
	out := make(chan callResult, 1)
	go func() {
		v, err := q.wait(ctx)
		out <- callResult{value: v, err: err}
	}()
	return out
}

// inspect is call's Inspect.
func (r *rig) inspect(ctx context.Context, fn func(statechart.View[st], *tctx)) <-chan error {
	r.t.Helper()
	env, err := r.a.sendInspect(ctx, fn)
	require.NoError(r.t, err)
	out := make(chan error, 1)
	go func() { out <- waitInspect(ctx, env) }()
	return out
}

// block has the runner block on the actor's goroutine, until unblock.
func (r *rig) block() {
	r.t.Helper()
	r.post(event{k: kBlock})
	recv(r.t, r.runner.blocked, "block")
}

func (r *rig) unblock() {
	r.t.Helper()
	select {
	case r.runner.unblock <- struct{}{}:
	case <-time.After(failAfter):
		r.t.Fatal("the runner isn't blocked")
	}
}

func (r *rig) nextJob(name string) *job {
	r.t.Helper()
	j := recv(r.t, r.runner.jobs, "job "+name)
	require.Equal(r.t, name, j.name)
	return j
}

func (r *rig) openCalls() int {
	r.a.calls.mu.Lock()
	defer r.a.calls.mu.Unlock()
	return len(r.a.calls.open)
}

// held is how many events wait in a held mailbox: none when it isn't held.
func (r *rig) held() int {
	r.a.mailbox.mu.Lock()
	defer r.a.mailbox.mu.Unlock()
	if !r.a.mailbox.held {
		return 0
	}
	return len(r.a.mailbox.queue)
}

func (r *rig) committed(want ...string) {
	r.t.Helper()
	assert.Equal(r.t, append([]string{"start"}, want...), r.store.log())
}

// fakeClock is time that only moves when a test says so.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Duration
	seq     int
	created []*fakeTimer
}

type fakeTimer struct {
	c       *fakeClock
	at      time.Duration
	seq     int
	f       func()
	pending bool
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	t := &fakeTimer{c: c, at: c.now + d, seq: c.seq, f: f, pending: true}
	c.created = append(c.created, t)
	return t
}

func (t *fakeTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := t.pending
	t.pending = false
	return was
}

// Deliver runs the callback whether or not the timer was stopped: a Stop that
// lost the race against the timer going off.
func (t *fakeTimer) Deliver() { t.f() }

// Advance moves time on, firing the timers that fall due, in order, each on
// the caller's goroutine.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	target := c.now + d
	for {
		t := c.earliestLocked(target)
		if t == nil {
			break
		}
		c.now, t.pending = t.at, false
		c.mu.Unlock()
		t.f()
		c.mu.Lock()
	}
	c.now = target
	c.mu.Unlock()
}

func (c *fakeClock) earliestLocked(by time.Duration) *fakeTimer {
	var first *fakeTimer
	for _, t := range c.created {
		if t.pending && t.at <= by && (first == nil || t.at < first.at || t.at == first.at && t.seq < first.seq) {
			first = t
		}
	}
	return first
}

// Pending is how long until each armed timer goes off, soonest first.
func (c *fakeClock) Pending() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []time.Duration
	for _, t := range c.created {
		if t.pending {
			out = append(out, t.at-c.now)
		}
	}
	slices.Sort(out)
	return out
}

func (c *fakeClock) Last() *fakeTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.created[len(c.created)-1]
}
