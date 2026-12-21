package chartactor

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lowaa/go-statechart"
)

// probeRunner does effects with real goroutines and real time.
type probeRunner struct {
	a          *actorT
	onActor    func() bool
	doneSeen   *atomic.Bool
	violations chan string
	seq        atomic.Int64

	mu     sync.Mutex
	scoped []*atomic.Bool // returned flags of every scoped job started
}

func (p *probeRunner) bad(format string, args ...any) {
	select {
	case p.violations <- fmt.Sprintf(format, args...):
	default:
	}
}

func (p *probeRunner) checkAlive(where string) {
	if p.doneSeen.Load() {
		p.bad("%s ran after Done", where)
	}
}

func (p *probeRunner) work(ret *atomic.Bool) func(ctx context.Context) (event, bool) {
	return func(ctx context.Context) (event, bool) {
		p.checkAlive("work")
		if ret != nil {
			defer ret.Store(true)
		}
		t := time.NewTimer(time.Duration(rand.IntN(200)) * time.Microsecond)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			if rand.IntN(4) == 0 { // stubborn for a moment
				time.Sleep(50 * time.Microsecond)
			}
		}
		return note(fmt.Sprintf("out%d", p.seq.Add(1))), true
	}
}

func (p *probeRunner) Run(ctx context.Context, f any, s *stepT) {
	w := s.Work
	p.checkAlive("runner")
	if !p.onActor() {
		p.bad("runner off the actor")
	}
	switch f := f.(type) {
	case jobFx:
		switch f.how {
		case goJob:
			w.Go(p.work(nil))
		case scopedJobKind:
			ret := &atomic.Bool{}
			p.mu.Lock()
			p.scoped = append(p.scoped, ret)
			p.mu.Unlock()
			w.GoScoped(f.scope, p.work(ret))
		case afterScopeJob:
			p.mu.Lock()
			before := append([]*atomic.Bool(nil), p.scoped...)
			p.mu.Unlock()
			w.AfterScope([]st{f.scope}, func(ctx context.Context) (event, bool) {
				for i, r := range before {
					if !r.Load() {
						p.bad("AfterScope began before scoped job %d returned", i)
					}
				}
				return p.work(nil)(ctx)
			})
		}
	case afterFx:
		w.After(time.Duration(rand.IntN(100))*time.Microsecond, f.ev)
	case postFx:
		_ = p.a.Post(ctx, f.ev)
	}
}

type outcomeKind int

const (
	oOK outcomeKind = iota
	oWithdrawn
	oAbandoned
	oDropped
	oClosed
	oUnhandled
	oOther
)

func classify(err error) outcomeKind {
	switch {
	case err == nil:
		return oOK
	case errors.Is(err, ErrWithdrawn):
		return oWithdrawn
	case errors.Is(err, ErrAbandoned):
		return oAbandoned
	case errors.Is(err, ErrDropped):
		return oDropped
	case errors.Is(err, ErrClosed):
		return oClosed
	case errors.Is(err, statechart.ErrUnhandled):
		return oUnhandled
	}
	return oOther
}

// Many callers, posters, cancellations and a Close at a random moment, on
// real goroutines and real time, checking the actor's promises hold in every
// interleaving the scheduler finds: each call answered once and correctly,
// nothing withdrawn that ran, nothing run after Done, no goroutine left. The
// sleeps here only vary the timing; nothing waits on them.
func TestRandomInterleavings(t *testing.T) {
	// 100 runs take about two seconds, which is enough to find the races
	// this has found; -short takes a fifth. It is kept, sleeps and all, only
	// while it stays this fast (docs/chartactor.md).
	iters := 100
	if testing.Short() {
		iters = 20
	}
	base := runtime.NumGoroutine()
	for i := range iters {
		probeOnce(t, i, i%2 == 0)
		if t.Failed() {
			return
		}
	}
	// Real timers that lost their Stop race may still be returning; give them
	// a moment, then the count must be back to the baseline.
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > base && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > base {
		t.Fatalf("goroutines: %d before, %d after\n%s", base, n, stacks())
	}
}

// probe is one run of TestRandomInterleavings: an actor, the probing runner,
// and what the callers and the commit hook saw.
type probe struct {
	t      *testing.T
	iter   int
	retry  bool
	a      *actorT
	p      *probeRunner
	actorG atomic.Int64
	runErr chan error

	mu        sync.Mutex
	committed map[string]int
	recs      []callRec
}

type callRec struct {
	arg     string
	kind    kind
	outcome outcomeKind
	value   any
	err     error
}

func probeOnce(t *testing.T, iter int, retry bool) {
	pr := &probe{t: t, iter: iter, retry: retry, committed: map[string]int{}, runErr: make(chan error, 1)}
	pr.p = &probeRunner{doneSeen: &atomic.Bool{}, violations: make(chan string, 16)}
	pr.p.onActor = func() bool { return goroutineID() == pr.actorG.Load() }
	pr.a = New(pr.config())
	pr.p.a = pr.a
	go func() { pr.runErr <- pr.a.Run(context.Background()) }()
	go pr.closeAtRandom()
	pr.drive()
	pr.finish()
	pr.check()
}

func (pr *probe) config() *config {
	m := definition(pr.t).New(&tctx{}, nil)
	m.OnCommit(pr.commit)
	var laterArmed atomic.Bool
	cfg := &config{
		Machine: m, Start: note("start"), Runner: pr.p, Abandoned: quitOnAbandon,
		AfterEvent: func(_ context.Context, h *Handled[st, event, *tctx]) {
			w := h.Work
			pr.actorG.Store(goroutineID())
			pr.p.checkAlive("AfterEvent")
			if laterArmed.CompareAndSwap(false, true) {
				w.Later(time.Duration(rand.IntN(100))*time.Microsecond, func(context.Context, statechart.View[st], *tctx, *workT) {
					pr.p.checkAlive("Later")
					if !pr.p.onActor() {
						pr.p.bad("Later off the actor")
					}
					laterArmed.Store(false)
				})
			}
		},
	}
	if pr.retry {
		cfg.Retry = &RetryPolicy{After: 50 * time.Microsecond}
	}
	return cfg
}

func (pr *probe) commit(_ context.Context, cm *statechart.Commit[st, event, *tctx]) error {
	pr.actorG.Store(goroutineID())
	if pr.retry && cm.Event.arg != "start" && rand.IntN(8) == 0 {
		return errRefused
	}
	pr.mu.Lock()
	defer pr.mu.Unlock()
	if cm.Event.arg != "" {
		pr.committed[fmt.Sprint(cm.Event.k, ":", cm.Event.arg)]++
	}
	return nil
}

func (pr *probe) closeAtRandom() {
	time.Sleep(time.Duration(rand.IntN(30000)) * time.Microsecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := pr.a.Close(ctx); err != nil {
		pr.p.bad("Close: %v", err)
	}
}

// drive runs 8 callers of 40 random operations each, and waits for them.
func (pr *probe) drive() {
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for n := range 40 {
				pr.op(fmt.Sprintf("i%d-g%d-n%d", pr.iter, g, n))
			}
		})
	}
	waited := make(chan struct{})
	go func() { wg.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(20 * time.Second):
		pr.t.Fatalf("iter %d: callers stuck\n%s", pr.iter, stacks())
	}
}

// randomCtx is a caller's context: given up at once, a moment later, or
// never.
func randomCtx() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	switch rand.IntN(4) {
	case 0:
		cancel()
	case 1:
		time.AfterFunc(time.Duration(rand.IntN(50))*time.Microsecond, cancel)
	}
	return ctx, cancel
}

func (pr *probe) op(arg string) {
	ctx, cancel := randomCtx()
	defer cancel()
	var opts []PostOption
	if rand.IntN(3) == 0 {
		opts = append(opts, Durable())
	}
	bg := context.Background()
	switch rand.IntN(9) {
	case 0, 1:
		k := []kind{kNote, kAsk}[rand.IntN(2)]
		v, err := pr.a.Call(ctx, callOf(k, arg), opts...)
		pr.record(callRec{arg: arg, kind: k, outcome: classify(err), value: v, err: err})
	case 2:
		_, err := pr.a.Call(ctx, func(id CallID) event { return event{k: kBegin, id: id, arg: arg, job: "s"} }, opts...)
		pr.record(callRec{arg: arg, kind: kBegin, outcome: classify(err), err: err})
	case 3:
		_ = pr.a.Post(bg, event{k: kFinish, arg: arg, job: "c"})
	case 4:
		_ = pr.a.Post(ctx, note(arg))
	case 5:
		_ = pr.a.Post(bg, event{k: kSpawn, job: "g"})
	case 6:
		_ = pr.a.Post(bg, event{k: kArm, arg: arg})
	case 7:
		_ = pr.a.Post(bg, event{k: kRelay, arg: arg + "r"})
	case 8:
		pr.inspect(ctx)
	}
}

func (pr *probe) inspect(ctx context.Context) {
	err := pr.a.Inspect(ctx, func(statechart.View[st], *tctx) {
		if !pr.p.onActor() {
			pr.p.bad("Inspect off the actor")
		}
	})
	if k := classify(err); k == oOther || k == oUnhandled {
		pr.p.bad("Inspect: %v", err)
	}
}

func (pr *probe) record(r callRec) {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	pr.recs = append(pr.recs, r)
}

func (pr *probe) finish() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := pr.a.Close(ctx); err != nil {
		pr.t.Fatalf("iter %d: final Close: %v", pr.iter, err)
	}
	<-pr.a.Done()
	pr.p.doneSeen.Store(true)
	if err := <-pr.runErr; err != nil {
		pr.t.Errorf("iter %d: Run: %v", pr.iter, err)
	}
	// Anything that would run after Done gets a chance to show.
	time.Sleep(200 * time.Microsecond)
}

func (pr *probe) check() {
	pr.a.calls.mu.Lock()
	open := len(pr.a.calls.open)
	pr.a.calls.mu.Unlock()
	if open != 0 {
		pr.t.Errorf("iter %d: %d calls left open", pr.iter, open)
	}
	close(pr.p.violations)
	for v := range pr.p.violations {
		pr.t.Errorf("iter %d: %s", pr.iter, v)
	}
	for arg, n := range pr.committed {
		if n > 1 {
			pr.t.Errorf("iter %d: %s committed %d times", pr.iter, arg, n)
		}
	}
	for _, r := range pr.recs {
		pr.checkCall(r, pr.committed[fmt.Sprint(r.kind, ":", r.arg)])
	}
}

// checkCall checks a call's answer against how often its event committed.
func (pr *probe) checkCall(r callRec, n int) {
	bad := func(format string, args ...any) {
		pr.t.Errorf("iter %d: %s: %s", pr.iter, r.arg, fmt.Sprintf(format, args...))
	}
	switch r.outcome {
	case oOK:
		if r.kind != kBegin && n != 1 {
			bad("answered OK but committed %d times", n)
		}
		if r.kind == kAsk && r.value != "re:"+r.arg {
			bad("got value %v", r.value)
		}
	case oWithdrawn, oClosed:
		if n != 0 {
			bad("%v but committed", r.err)
		}
	case oDropped:
		if r.kind != kBegin && n != 0 {
			bad("dropped but committed")
		}
	case oUnhandled:
		if r.kind != kBegin {
			bad("%v", r.err)
		}
	case oOther:
		if !errors.Is(r.err, statechart.ErrCommit) || pr.retry {
			bad("unexpected %v", r.err)
		}
	}
}

func stacks() []byte {
	buf := make([]byte, 1<<20)
	return buf[:runtime.Stack(buf, true)]
}
