package fsmtest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeTB records Errorf calls; the embedded nil testing.TB panics if anything
// else is reached.
type fakeTB struct {
	testing.TB
	errs []string
}

func (f *fakeTB) Helper() {}

func (f *fakeTB) Errorf(format string, args ...any) {
	f.errs = append(f.errs, fmt.Sprintf(format, args...))
}

func (f *fakeTB) all() string { return strings.Join(f.errs, "\n") }

type inner struct{ N int }

type logger struct{ Prefix string }

type subject struct {
	Name   string
	Tags   []string
	Meta   map[string]int
	Inner  *inner
	When   time.Time
	Ch     chan int
	Fn     func()
	Logger *logger
	fix    func(o, c *subject)
	hidden []int
	Config struct{ Store *inner }
}

// good builds a fully populated subject.
func good() *subject {
	s := &subject{
		Name: "x", Tags: []string{"a", "b"}, Meta: map[string]int{"k": 1}, Inner: &inner{N: 1},
		When: time.Now(), Ch: make(chan int), Fn: func() {}, Logger: &logger{Prefix: "p"}, hidden: []int{1, 2},
	}
	s.Config.Store = &inner{N: 2}
	return s
}

func (s *subject) Clone() *subject {
	c := *s
	c.Tags = append([]string(nil), s.Tags...)
	c.Meta = map[string]int{}
	for k, v := range s.Meta {
		c.Meta[k] = v
	}
	in := *s.Inner
	c.Inner = &in
	c.hidden = append([]int(nil), s.hidden...)
	lg := *s.Logger
	c.Logger = &lg
	st := *s.Config.Store
	c.Config.Store = &st
	if s.fix != nil {
		s.fix(s, &c)
	}
	return &c
}

func check(t *testing.T, fix func(orig, clone *subject), opts ...Option) (bool, string) {
	t.Helper()
	f := &fakeTB{}
	s := good()
	s.fix = fix
	ok := AssertDeepClone(f, s, opts...)
	return ok, f.all()
}

func TestDeepCloneAcceptsACorrectClone(t *testing.T) {
	ok, msg := check(t, func(_, _ *subject) {})
	assert.True(t, ok, msg)
	assert.Empty(t, msg)
}

func TestDeepCloneFindsSharing(t *testing.T) {
	for name, tc := range map[string]struct {
		fix  func(o, c *subject)
		want string
	}{
		"slice":          {func(o, c *subject) { c.Tags = o.Tags }, "Tags: shares a backing array"},
		"map":            {func(o, c *subject) { c.Meta = o.Meta }, "Meta: shares a map"},
		"pointer":        {func(o, c *subject) { c.Inner = o.Inner }, "Inner: shares a pointer"},
		"nested pointer": {func(o, c *subject) { c.Config.Store = o.Config.Store }, "Config.Store: shares a pointer"},
		"unexported":     {func(o, c *subject) { c.hidden = o.hidden }, "hidden: shares a backing array"},
	} {
		t.Run(name, func(t *testing.T) {
			ok, msg := check(t, tc.fix)
			assert.False(t, ok)
			assert.Contains(t, msg, tc.want)
		})
	}
}

func TestDeepCloneFindsInequality(t *testing.T) {
	for name, tc := range map[string]struct {
		fix  func(o, c *subject)
		want string
	}{
		"dropped scalar":  {func(_, c *subject) { c.Name = "" }, "Name: differs"},
		"dropped slice":   {func(_, c *subject) { c.Tags = nil }, "Tags: differs"},
		"dropped map key": {func(_, c *subject) { delete(c.Meta, "k") }, "Meta: differs"},
		"changed element": {func(_, c *subject) { c.Meta["k"] = 9 }, "Meta[k]: differs"},
		"dropped pointer": {func(_, c *subject) { c.Inner = nil }, "Inner: differs"},
		"changed time":    {func(_, c *subject) { c.When = c.When.Add(time.Hour) }, "When: differs"},
	} {
		t.Run(name, func(t *testing.T) {
			ok, msg := check(t, tc.fix)
			assert.False(t, ok)
			assert.Contains(t, msg, tc.want)
		})
	}
}

func TestDeepCloneIgnoresSharedByDesign(t *testing.T) {
	// good() already shares the channel, the func and the Location of When.
	ok, msg := check(t, func(o, c *subject) { c.Logger = o.Logger }, Shared("Logger"))
	assert.True(t, ok, msg)

	ok, _ = check(t, func(o, c *subject) { c.Logger = o.Logger })
	assert.False(t, ok, "without Shared the logger is flagged")
}

type node struct {
	Next *node
	V    int
}

func (n *node) Clone() *node {
	c := &node{V: n.V}
	c.Next = c
	return c
}

type anyHolder struct{ V any }

func (h anyHolder) Clone() anyHolder { return anyHolder{V: h.V} }

type nums [2][]int

func (n nums) Clone() nums { return nums{append([]int(nil), n[0]...), n[1]} }

func TestDeepCloneSurvivesCycles(t *testing.T) {
	n := &node{V: 1}
	n.Next = n
	f := &fakeTB{}
	require.NotPanics(t, func() { assert.True(t, AssertDeepClone(f, n), f.all()) })
}

func TestDeepCloneThroughInterfacesAndArrays(t *testing.T) {
	f := &fakeTB{}
	assert.False(t, AssertDeepClone(f, anyHolder{V: &inner{N: 1}}))
	assert.Contains(t, f.all(), "V: shares a pointer")

	f = &fakeTB{}
	assert.False(t, AssertDeepClone(f, nums{{1}, {2}}))
	assert.Contains(t, f.all(), "[1]: shares a backing array")
	assert.NotContains(t, f.all(), "[0]")
}
