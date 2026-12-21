package chartactor

import (
	"context"
	"fmt"
	"reflect"

	"github.com/lowaa/go-statechart"
)

// PostOption tunes a Call.
type PostOption func(*postOptions)

type postOptions struct{ durable bool }

// Durable marks a Call's event whose cause is already stored, such as a
// message queued in a database: its caller giving up doesn't withdraw it.
// Close still drops it if it's queued, which is safe only because the owner
// replays it from its store on restart. A Post's event is never withdrawn,
// which is why Post takes no options.
func Durable() PostOption { return func(o *postOptions) { o.durable = true } }

func (a *Actor[S, K, E, C, F]) envelope(ctx context.Context, ev E, opts []PostOption) *envelope[E] {
	var o postOptions
	for _, opt := range opts {
		opt(&o)
	}
	return &envelope[E]{ev: ev, ctx: ctx, durable: o.durable}
}

// Post queues ev, and returns without waiting for it. ctx bounds only the
// queuing: done already, Post returns its error and queues nothing, but once
// Post has returned nil the event is never withdrawn. So a handler can pass
// its request's ctx, and the event isn't lost when the handler returns.
// Withdrawal is for a Call, whose caller is waiting. Its error, if any, goes
// to Config.OnError. Post fails with ErrClosed after Close, and with
// ErrMailboxFull when a bounded mailbox is full.
func (a *Actor[S, K, E, C, F]) Post(ctx context.Context, ev E) error {
	if err := ctx.Err(); err != nil {
		if a.mailbox.isClosed() {
			return ErrClosed
		}
		return err
	}
	return a.mailbox.put(own(ev), true)
}

// Call queues the event build makes from the call's ID, and waits for its
// reply: by default, the event's error from Fire, with a nil value, unless a
// Replier answers it or a Deferrer holds it back for a later microstep.
// Either way the answer comes after its step's effects have gone to the
// Runner and AfterEvent has run. ctx bounds the wait. Done before the actor
// begins the event, the call is withdrawn and returns ErrWithdrawn (unless
// it's Durable). Done after, the event runs on, and the caller gets
// ErrAbandoned; if the call was deferred, the actor posts Config.Abandoned's
// event for it, unless a step has already decided its answer, which waits
// only for that step's effects.
func (a *Actor[S, K, E, C, F]) Call(ctx context.Context, build func(id CallID) E, opts ...PostOption) (any, error) {
	q, err := a.send(ctx, build, opts)
	if err != nil {
		return nil, err
	}
	return q.wait(ctx)
}

// CallAs is Call, with the reply's value as a T: a Replier's value of the
// type asked for, or T's zero value for a reply with none, such as the
// default reply. A reply with an error is that error, and T's zero value:
// any value sent with it is dropped. A value of another type is ErrReplyType, naming both
// types, rather than a panic or a silent zero. T is the one type argument
// to give: CallAs[Plan](ctx, a, build).
func CallAs[T any, State, Kind comparable, Event statechart.HasKind[Kind], Ctx statechart.Cloner[Ctx], Effect any](
	ctx context.Context, a *Actor[State, Kind, Event, Ctx, Effect], build func(id CallID) Event, opts ...PostOption,
) (T, error) {
	var zero T
	v, err := a.Call(ctx, build, opts...)
	if err != nil || v == nil {
		return zero, err
	}
	t, ok := v.(T)
	if !ok {
		return zero, fmt.Errorf("%w: %T, not %v", ErrReplyType, v, reflect.TypeFor[T]())
	}
	return t, nil
}

// queuedCall is a call whose event is in the mailbox.
type queuedCall[E any] struct {
	calls   *calls
	env     *envelope[E]
	replies <-chan reply
}

func (a *Actor[S, K, E, C, F]) send(ctx context.Context, build func(id CallID) E, opts []PostOption) (*queuedCall[E], error) {
	id, replies := a.calls.add()
	env := a.envelope(ctx, build(id), opts)
	env.call = id
	if err := a.mailbox.put(env, true); err != nil {
		a.calls.remove(id)
		return nil, err
	}
	return &queuedCall[E]{calls: a.calls, env: env, replies: replies}, nil
}

func (q *queuedCall[E]) wait(ctx context.Context) (any, error) {
	select {
	case r := <-q.replies:
		return r.value, r.err
	case <-ctx.Done():
	}
	id := q.env.call
	if q.env.withdraw() {
		q.calls.remove(id)
		return nil, fmt.Errorf("%w: %w", ErrWithdrawn, ctx.Err())
	}
	if !q.calls.giveUp(id) {
		// Answered as the caller gave up: the reply is there to take.
		r := <-q.replies
		return r.value, r.err
	}
	return nil, fmt.Errorf("%w: %w", ErrAbandoned, ctx.Err())
}

// Inspect runs fn on the actor's goroutine, between events: for tests and
// rare queries, as AfterEvent is for status. It queues like an event, so it
// waits behind events held for a retry. fn must not keep or change c. ctx
// withdraws it as it does a Call. Given up after the actor began it, Inspect
// returns ErrAbandoned while fn may still be running, so fn must not write
// to the caller's variables unless the caller waits for it some other way.
func (a *Actor[S, K, E, C, F]) Inspect(ctx context.Context, fn func(v statechart.View[S], c C)) error {
	env, err := a.sendInspect(ctx, fn)
	if err != nil {
		return err
	}
	return waitInspect(ctx, env)
}

func (a *Actor[S, K, E, C, F]) sendInspect(ctx context.Context, fn func(v statechart.View[S], c C)) (*envelope[E], error) {
	env := &envelope[E]{ctx: ctx, inspected: make(chan error, 1)}
	env.inspect = func(context.Context) { fn(a.m, a.m.Context()) }
	if err := a.mailbox.put(env, true); err != nil {
		return nil, err
	}
	return env, nil
}

func waitInspect[E any](ctx context.Context, env *envelope[E]) error {
	select {
	case err := <-env.inspected:
		return err
	case <-ctx.Done():
	}
	if env.withdraw() {
		return fmt.Errorf("%w: %w", ErrWithdrawn, ctx.Err())
	}
	select {
	case err := <-env.inspected:
		return err
	default:
	}
	return fmt.Errorf("%w: %w", ErrAbandoned, ctx.Err())
}
