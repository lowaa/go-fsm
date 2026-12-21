// Command telephone plays a phone line on the terminal: it reads commands
// from stdin and prints what the phone asks the handset and the exchange to
// do, in old-school words. The exchange is simulated, and the outcomes of its
// routing go back to the phone as events.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/lowaa/go-statechart/examples/telephone"
)

func main() {
	if err := run(os.Stdin, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

const help = `commands:
  lift             pick up the receiver
  hang             put the receiver down
  dial 5551234     dial a number, one digit at a time
  ring alice       an incoming call from alice
  answer           the far end answers
  hangup-remote    the far end hangs up (or the caller gives up)
  wait             the dial timeout fires
  help             this text
  quit             leave`

// maxLine bounds a command line. Commands are short, so a longer line is
// not one, and the bound keeps a runaway input from filling memory.
const maxLine = 1 << 20

var errLineTooLong = fmt.Errorf("a line is longer than %d bytes", maxLine)

// run plays the line until quit or the end of input.
func run(in io.Reader, out io.Writer) error {
	phone, err := telephone.New(context.Background())
	if err != nil {
		return err
	}
	s := &session{phone: phone, out: &printer{w: out}}
	s.out.say("%s", "the line is quiet. type help for commands.")
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, maxLine)
	for !s.done && sc.Scan() {
		if err := s.command(strings.Fields(sc.Text())); err != nil {
			return err
		}
		if s.out.err != nil {
			return s.out.err
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			err = errLineTooLong
		}
		return fmt.Errorf("reading commands: %w", err)
	}
	return s.out.err
}

// printer remembers the first write error, so output code stays free of
// error handling and run reports it once.
type printer struct {
	w   io.Writer
	err error
}

func (p *printer) say(format string, args ...any) {
	if p.err == nil {
		_, p.err = fmt.Fprintf(p.w, format+"\n", args...)
	}
}

// session is the owner of one phone: it performs the phone's effects and
// feeds their outcomes back.
type session struct {
	phone    *telephone.Phone
	out      *printer
	exchange exchange
	done     bool
}

type handler func(s *session, args []string) error

var commands = map[string]handler{
	"lift":          func(s *session, _ []string) error { return s.fire(telephone.OffHook{}) },
	"hang":          func(s *session, _ []string) error { return s.fire(telephone.OnHook{}) },
	"answer":        func(s *session, _ []string) error { return s.fire(telephone.Answered{}) },
	"wait":          func(s *session, _ []string) error { return s.fire(telephone.Timeout{}) },
	"hangup-remote": (*session).hangUpRemote,
	"dial":          (*session).dial,
	"ring":          (*session).ring,
	"help":          func(s *session, _ []string) error { s.out.say("%s", help); return nil },
	"quit":          func(s *session, _ []string) error { s.done = true; return nil },
}

func (s *session) command(fields []string) error {
	if len(fields) == 0 {
		return nil
	}
	h, ok := commands[fields[0]]
	if !ok {
		s.out.say("?? %q: unknown command, try help", fields[0])
		return nil
	}
	if err := h(s, fields[1:]); err != nil {
		return err
	}
	if !s.done {
		s.status()
	}
	return nil
}

func (s *session) status() {
	if d := s.phone.Dialled(); d != "" {
		s.out.say("  [%v: %s]", s.phone.State(), d)
		return
	}
	s.out.say("  [%v]", s.phone.State())
}

func (s *session) dial(args []string) error {
	number := strings.Join(args, "")
	if number == "" || strings.ContainsFunc(number, func(r rune) bool { return !strings.ContainsRune("0123456789*#", r) }) {
		s.out.say("dial what? for example: dial 5551234")
		return nil
	}
	for _, d := range number {
		if err := s.fire(telephone.Digit{D: d}); err != nil {
			return err
		}
	}
	return nil
}

// ring is the exchange putting a call through. It checks the line first: a
// caller whose call can't be delivered is told it is busy.
func (s *session) ring(args []string) error {
	if len(args) == 0 {
		s.out.say("ring who? for example: ring alice")
		return nil
	}
	from := args[0]
	if !s.phone.Is(telephone.Idle) {
		s.out.say("(the exchange tells %s: busy)", from)
		return nil
	}
	s.out.say("(%s is calling)", from)
	return s.fire(telephone.Incoming{From: from})
}

// hangUpRemote is the other party leaving, which the exchange reports as a
// different event before and after the call was answered.
func (s *session) hangUpRemote(_ []string) error {
	if s.phone.Is(telephone.Ringing) {
		return s.fire(telephone.CallerGone{})
	}
	return s.fire(telephone.RemoteHangUp{})
}

// fire hands the phone an event, performs its effects and fires the
// outcomes the exchange gives, until nothing more comes back.
func (s *session) fire(ev telephone.Event) error {
	effects, err := s.phone.Handle(context.Background(), ev)
	if err != nil {
		return err
	}
	var outcomes []telephone.Event
	for _, e := range effects {
		s.out.say("%s", words(e))
		if r, ok := e.(telephone.Route); ok {
			outcomes = append(outcomes, s.exchange.route(r))
		}
	}
	for _, o := range outcomes {
		if err := s.fire(o); err != nil {
			return err
		}
	}
	return nil
}
