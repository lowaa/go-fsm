package charttest

import (
	"fmt"
	"math"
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
		"short slice":     {func(_, c *subject) { c.Tags = c.Tags[:1] }, "Tags: differs: original has 2 elements, clone 1"},
		"renamed map key": {func(_, c *subject) { c.Meta = map[string]int{"other": 1} }, "Meta[k]: differs: missing from the clone"},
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

func TestDeepCloneSurvivesSliceCycles(t *testing.T) {
	orig := []any{nil}
	orig[0] = orig
	cl := &cyclicSlice{S: orig}
	f := &fakeTB{}
	done := make(chan bool, 1)
	go func() { done <- AssertDeepClone(f, cl) }()
	assert.True(t, <-done, f.all())
}

// cyclicSlice's Clone rebuilds the cycle in a fresh slice.
type cyclicSlice struct{ S []any }

func (c *cyclicSlice) Clone() *cyclicSlice {
	n := make([]any, 1)
	n[0] = n
	return &cyclicSlice{S: n}
}

type zeroSized struct {
	P *struct{}
	S []struct{}
}

func (z zeroSized) Clone() zeroSized { return zeroSized{P: &struct{}{}, S: make([]struct{}, len(z.S))} }

func TestDeepCloneIgnoresZeroSizeIdentity(t *testing.T) {
	f := &fakeTB{}
	assert.True(t, AssertDeepClone(f, zeroSized{P: &struct{}{}, S: make([]struct{}, 3)}), f.all())
}

type floaty struct {
	F float64
	C complex128
}

func (f floaty) Clone() floaty { return f }

func TestDeepCloneTreatsNaNsAsEqual(t *testing.T) {
	f := &fakeTB{}
	assert.True(t, AssertDeepClone(f, floaty{F: math.NaN(), C: complex(math.NaN(), 0)}), f.all())
}

// becoming's Clone is whatever to says, whatever the original holds.
type becoming struct {
	floaty
	to floaty
}

func (b becoming) Clone() becoming { return becoming{floaty: b.to, to: b.to} }

func TestDeepCloneFindsANaNOnOneSideOnly(t *testing.T) {
	nan, cnan := math.NaN(), complex(math.NaN(), 0)
	for name, tc := range map[string]struct {
		from, to floaty
		want     string
	}{
		"float lost":     {floaty{F: nan}, floaty{F: 1}, "floaty.F: differs"},
		"float gained":   {floaty{F: 1}, floaty{F: nan}, "floaty.F: differs"},
		"complex lost":   {floaty{C: cnan}, floaty{C: 1}, "floaty.C: differs"},
		"complex gained": {floaty{C: 1}, floaty{C: cnan}, "floaty.C: differs"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeTB{}
			assert.False(t, AssertDeepClone(f, becoming{floaty: tc.from, to: tc.to}, Shared("to")))
			assert.Contains(t, f.all(), tc.want)
		})
	}
}

func TestDeepCloneReportsANilMismatchOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		fix  func(o, c *subject)
		want string
	}{
		"nil slice, filled clone": {func(o, c *subject) { o.Tags, c.Tags = nil, []string{"a"} }, "Tags: differs: original nil is true, clone nil is false"},
		"slice dropped":           {func(_, c *subject) { c.Tags = nil }, "Tags: differs: original nil is false, clone nil is true"},
		"nil map, empty clone":    {func(o, c *subject) { o.Meta, c.Meta = nil, map[string]int{} }, "Meta: differs: original nil is true, clone nil is false"},
		"map dropped":             {func(_, c *subject) { c.Meta = nil }, "Meta: differs: original nil is false, clone nil is true"},
	} {
		t.Run(name, func(t *testing.T) {
			ok, msg := check(t, tc.fix)
			assert.False(t, ok)
			assert.Equal(t, tc.want, msg)
		})
	}
}

func TestDeepCloneComparesTimeByInstantAndZone(t *testing.T) {
	zone := time.FixedZone("X", 3600)
	ok, msg := check(t, func(o, c *subject) {
		o.When = time.Now().In(zone)
		c.When = o.When.UTC()
	})
	assert.False(t, ok)
	assert.Contains(t, msg, "When: differs")

	ok, msg = check(t, func(o, c *subject) {
		o.When = time.Now().In(zone)
		c.When = o.When.Round(0)
	})
	assert.True(t, ok, msg)
}

func TestDeepCloneAcceptsNilMapsAndSlices(t *testing.T) {
	ok, msg := check(t, func(o, c *subject) {
		o.Meta, c.Meta = nil, nil
		o.Tags, c.Tags = nil, nil
	})
	assert.True(t, ok, msg)
}

// drifting's Clone is not equal to the original, at the root.
type drifting int

func (d drifting) Clone() drifting { return d + 1 }

func TestDeepCloneNamesTheRootWhenItDiffers(t *testing.T) {
	f := &fakeTB{}
	assert.False(t, AssertDeepClone(f, drifting(1)))
	assert.Equal(t, []string{"<root>: differs: original 1, clone 2"}, f.errs)
}

type ifaceHolder struct {
	V   any
	fix func(o, c *ifaceHolder)
}

func (h *ifaceHolder) Clone() *ifaceHolder {
	c := *h
	if h.fix != nil {
		h.fix(h, &c)
	}
	return &c
}

func TestDeepCloneFindsInterfaceMismatches(t *testing.T) {
	for name, tc := range map[string]struct {
		orig any
		fix  func(o, c *ifaceHolder)
		want string
	}{
		"dropped": {1, func(_, c *ifaceHolder) { c.V = nil }, "V: differs: original nil is false, clone nil is true"},
		"retyped": {1, func(_, c *ifaceHolder) { c.V = "1" }, "V: differs: original holds int, clone holds string"},
		"changed": {1, func(_, c *ifaceHolder) { c.V = 2 }, "V: differs: original 1, clone 2"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeTB{}
			assert.False(t, AssertDeepClone(f, &ifaceHolder{V: tc.orig, fix: tc.fix}))
			assert.Equal(t, []string{tc.want}, f.errs)
		})
	}

	f := &fakeTB{}
	assert.True(t, AssertDeepClone(f, &ifaceHolder{V: 1}), f.all())
	assert.True(t, AssertDeepClone(f, &ifaceHolder{}), f.all())
}

// hiddenTime keeps its time.Time unexported, so only its fields can be
// compared.
type hiddenTime struct {
	when time.Time
	fix  func(o, c *hiddenTime)
}

func (h *hiddenTime) Clone() *hiddenTime {
	c := *h
	if h.fix != nil {
		h.fix(h, &c)
	}
	return &c
}

func TestDeepCloneComparesUnexportedTimeByFields(t *testing.T) {
	zone := time.FixedZone("X", 3600)
	for name, tc := range map[string]struct {
		fix func(o, c *hiddenTime)
		ok  bool
	}{
		"copy":                 {func(_, _ *hiddenTime) {}, true},
		"other instant":        {func(o, c *hiddenTime) { c.when = o.when.Add(time.Second) }, false},
		"other zone":           {func(o, c *hiddenTime) { o.when = o.when.In(zone); c.when = o.when.UTC() }, false},
		"monotonic dropped":    {func(o, c *hiddenTime) { c.when = o.when.Round(0) }, false},
		"same zone, same wall": {func(o, c *hiddenTime) { o.when = o.when.In(zone); c.when = o.when }, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeTB{}
			h := &hiddenTime{when: time.Now(), fix: tc.fix}
			assert.Equal(t, tc.ok, AssertDeepClone(f, h), f.all())
			if !tc.ok {
				assert.Equal(t, []string{"when: differs: original and clone hold different times"}, f.errs)
			}
		})
	}
}

type cyclicMap struct{ M map[string]any }

// Clone rebuilds the cycle in a fresh map.
func (c *cyclicMap) Clone() *cyclicMap {
	n := map[string]any{}
	n["self"] = n
	return &cyclicMap{M: n}
}

func TestDeepCloneSurvivesMapCycles(t *testing.T) {
	m := map[string]any{}
	m["self"] = m
	f := &fakeTB{}
	assert.True(t, AssertDeepClone(f, &cyclicMap{M: m}), f.all())
}
