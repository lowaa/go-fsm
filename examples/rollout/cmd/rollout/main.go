// Command rollout replays a scripted canary deploy, a good one or a bad one,
// against a simulated cluster and metrics source, in simulated time. It
// prints the audit log as it goes, and logs every microstep to stderr.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"time"

	"github.com/lowaa/go-statechart/chartslog"
	"github.com/lowaa/go-statechart/examples/rollout"
)

func main() {
	deploy := flag.String("deploy", "good", "the deploy to replay: good or bad")
	flag.Parse()
	if err := run(*deploy, os.Stdout, os.Stderr); err != nil {
		log.Fatal(err)
	}
}

// run replays the deploy named, printing the audit log to out and the
// microsteps to logs.
func run(deploy string, out, logs io.Writer) error {
	sc, ok := scripts[deploy]
	if !ok {
		return fmt.Errorf("no deploy %q: good or bad", deploy)
	}
	r, err := newReplay(sc, out, logs)
	if err != nil {
		return err
	}
	return r.play(sc)
}

// replay drives a controller through a script. It keeps the simulation in
// step with the actor: before it moves time or acts again, every event it
// caused has been handled. It counts them: one for each thing it posts or
// timer it fires, and one for each piece of work an event started, as each
// reports back with an event of its own (the simulated cluster and metrics
// answer at once, so none is cancelled first).
type replay struct {
	clock   *clock
	ctl     *rollout.Controller
	out     *printer
	reports chan rollout.Report
	owed    int
	// done is closed when Run has returned, with its error in runErr.
	done   chan struct{}
	runErr error
	stop   context.CancelFunc
}

func newReplay(sc *script, out, logs io.Writer) (*replay, error) {
	c := &clock{}
	p := &printer{w: out, clock: c}
	r := &replay{clock: c, out: p, reports: make(chan rollout.Report, 64), done: make(chan struct{})}
	ctl, err := rollout.New(&rollout.Config{
		Plan: sc.plan, Policy: sc.policy, Clock: c,
		Cluster: cluster{}, Metrics: &metrics{clock: c, rate: sc.rate}, Audit: &audit{p: p},
		Observer:  chartslog.New[rollout.State, rollout.Kind, rollout.Event](newLogger(logs)),
		Processed: func(rep rollout.Report) { r.reports <- rep },
	})
	if err != nil {
		return nil, err
	}
	r.ctl = ctl
	return r, nil
}

// newLogger logs without the time: the wall clock means nothing here.
func newLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))
}

func (r *replay) play(sc *script) error {
	ctx, stop := context.WithCancel(context.Background())
	r.stop = stop
	r.owed++ // the start's report, so its row is printed before anything else
	go func() {
		defer close(r.done)
		r.runErr = r.ctl.Run(ctx)
	}()
	if err := r.settle(); err != nil {
		return r.end(err)
	}
	r.out.say("%s", sc.title)
	for _, a := range sc.actions {
		if err := r.until(a.at); err != nil {
			return r.end(err)
		}
		r.clock.moveTo(a.at)
		r.out.say("> %s", a.say)
		if err := a.do(r); err != nil {
			return r.end(err)
		}
		if err := r.settle(); err != nil {
			return r.end(err)
		}
	}
	err := r.until(sc.end)
	if err == nil {
		r.out.say("%v", r.ctl.Status())
	}
	return r.end(err)
}

func (r *replay) end(err error) error {
	// The simulated cluster answers at once, so nothing can hold Close.
	_ = r.ctl.Close(context.Background())
	r.stop()
	<-r.done
	if err == nil && r.runErr != nil && !errors.Is(r.runErr, context.Canceled) {
		err = r.runErr
	}
	if err == nil {
		err = r.out.failed()
	}
	return err
}

// until fires the timers due by t, one at a time, letting the actor settle
// after each. Time stops at the last of them.
func (r *replay) until(t time.Duration) error {
	for {
		r.owed++
		if !r.clock.fireNext(t) {
			r.owed--
			return nil
		}
		if err := r.settle(); err != nil {
			return err
		}
	}
}

// settle waits for every event owed to be handled.
func (r *replay) settle() error {
	for r.owed > 0 {
		select {
		case rep := <-r.reports:
			r.owed += rep.Work - 1
		case <-r.done:
			return fmt.Errorf("the controller stopped: %w", r.runErr)
		}
	}
	return nil
}

func (r *replay) post(f func() error) error {
	r.owed++
	return f()
}

func (r *replay) start() error  { return r.post(r.ctl.Start) }
func (r *replay) pause() error  { return r.post(r.ctl.Pause) }
func (r *replay) resume() error { return r.post(r.ctl.Resume) }

func approve(step int, by string) func(*replay) error {
	return func(r *replay) error {
		r.owed++
		if err := r.ctl.Approve(context.Background(), r.ctl.NewApproval(step, by)); err != nil {
			r.out.say("  approve: %v", err)
		}
		return nil
	}
}

// promote waits for the actor to settle before it reads Promote's answer:
// the answer comes only once the step's weight is set.
func (r *replay) promote() error {
	r.owed++
	type answer struct {
		weight int
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		w, err := r.ctl.Promote(context.Background())
		answered <- answer{w, err}
	}()
	if err := r.settle(); err != nil {
		return err
	}
	if a := <-answered; a.err != nil {
		r.out.say("  promote: %v", a.err)
	} else {
		r.out.say("  promote: at %d%%", a.weight)
	}
	return nil
}
