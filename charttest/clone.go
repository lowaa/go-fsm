// Package charttest has test helpers for definitions and contexts built on
// go-statechart.
package charttest

import (
	"fmt"
	"math"
	"math/cmplx"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/lowaa/go-statechart"
)

// Option tunes AssertDeepClone.
type Option func(*cloneCheck)

// Shared marks fields that a Clone deliberately shares with the original, by
// Go field path from the context: "Logger", "Config.Store". Elements are not
// named, so a shared field is skipped whole.
func Shared(fields ...string) Option {
	return func(c *cloneCheck) {
		for _, f := range fields {
			c.shared[f] = true
		}
	}
}

// AssertDeepClone calls c.Clone() and walks the two together by reflection.
// It reports, with t.Errorf and the field path, any difference between them,
// and any pointer, non-empty slice or map they share, as a shallow Clone
// would. Two NaNs are equal. Pointers to, and slices of, zero-size types are
// never flagged as shared, since Go gives every zero-size allocation one
// address.
//
// time.Time is compared by value: the same instant (Equal) in the same zone
// (Location().String()), ignoring the monotonic reading, so a clone that
// converts to UTC is reported. A time.Time in an unexported field can't be
// asked those methods, so its fields are compared directly: the monotonic
// reading counts, and the location is compared by pointer.
//
// Map keys are matched by the original's key value, so a clone that deep
// copies pointer keys is reported as missing entries, and a pointer key
// shared with the original isn't flagged.
//
// Channels, funcs and unsafe pointers are never flagged, nor are the fields
// named by Shared. Unexported fields are checked too. It returns true when
// nothing was reported.
func AssertDeepClone[Ctx statechart.Cloner[Ctx]](t testing.TB, c Ctx, opts ...Option) bool {
	t.Helper()
	ck := &cloneCheck{shared: map[string]bool{}, seen: map[visit]bool{}}
	for _, o := range opts {
		o(ck)
	}
	clone := c.Clone()
	a, b := reflect.ValueOf(&c).Elem(), reflect.ValueOf(&clone).Elem()
	ck.walk("", a, b)
	sort.Strings(ck.findings)
	for _, f := range ck.findings {
		t.Errorf("%s", f)
	}
	return len(ck.findings) == 0
}

type visit struct {
	typ  reflect.Type
	a, b uintptr
	n    int
}

type cloneCheck struct {
	shared   map[string]bool
	seen     map[visit]bool
	findings []string
}

var timeType = reflect.TypeOf(time.Time{})

func (ck *cloneCheck) report(path, msg string) {
	if path == "" {
		path = "<root>"
	}
	ck.findings = append(ck.findings, fmt.Sprintf("%s: %s", path, msg))
}

func (ck *cloneCheck) walk(path string, a, b reflect.Value) {
	if ck.shared[path] {
		return
	}
	switch a.Kind() {
	case reflect.Pointer:
		ck.walkPointer(path, a, b)
	case reflect.Interface:
		ck.walkInterface(path, a, b)
	case reflect.Struct:
		ck.walkStruct(path, a, b)
	case reflect.Slice:
		ck.walkSlice(path, a, b)
	case reflect.Array:
		for i := range a.Len() {
			ck.walk(fmt.Sprintf("%s[%d]", path, i), a.Index(i), b.Index(i))
		}
	case reflect.Map:
		ck.walkMap(path, a, b)
	case reflect.Chan, reflect.Func, reflect.UnsafePointer, reflect.Invalid:
	default:
		if sameNaN(a, b) {
			return
		}
		if !a.Equal(b) {
			ck.report(path, fmt.Sprintf("differs: original %v, clone %v", a, b))
		}
	}
}

// first reports whether the pair was already walked, so a cycle ends.
func (ck *cloneCheck) first(a, b reflect.Value) bool {
	n := 0
	if a.Kind() == reflect.Slice {
		n = a.Len()
	}
	v := visit{a.Type(), a.Pointer(), b.Pointer(), n}
	if ck.seen[v] {
		return false
	}
	ck.seen[v] = true
	return true
}

func (ck *cloneCheck) nilMismatch(path string, a, b reflect.Value) bool {
	if a.IsNil() == b.IsNil() {
		return false
	}
	ck.report(path, fmt.Sprintf("differs: original nil is %t, clone nil is %t", a.IsNil(), b.IsNil()))
	return true
}

func (ck *cloneCheck) walkPointer(path string, a, b reflect.Value) {
	if (a.IsNil() && b.IsNil()) || ck.nilMismatch(path, a, b) {
		return
	}
	if a.Pointer() == b.Pointer() && a.Type().Elem().Size() > 0 {
		ck.report(path, "shares a pointer with the original")
		return
	}
	if ck.first(a, b) {
		ck.walk(path, a.Elem(), b.Elem())
	}
}

func (ck *cloneCheck) walkInterface(path string, a, b reflect.Value) {
	if (a.IsNil() && b.IsNil()) || ck.nilMismatch(path, a, b) {
		return
	}
	if a.Elem().Type() != b.Elem().Type() {
		ck.report(path, fmt.Sprintf("differs: original holds %v, clone holds %v", a.Elem().Type(), b.Elem().Type()))
		return
	}
	ck.walk(path, a.Elem(), b.Elem())
}

func (ck *cloneCheck) walkStruct(path string, a, b reflect.Value) {
	if a.Type() == timeType {
		ck.walkTime(path, a, b)
		return
	}
	for i := range a.NumField() {
		name := a.Type().Field(i).Name
		if path != "" {
			name = path + "." + name
		}
		ck.walk(name, a.Field(i), b.Field(i))
	}
}

// walkTime compares a time.Time by instant and zone name, not by its
// monotonic reading or *Location pointer, which copies share by design.
func (ck *cloneCheck) walkTime(path string, a, b reflect.Value) {
	if !a.CanInterface() {
		ck.walkHiddenTime(path, a, b)
		return
	}
	ta, tb := a.Interface().(time.Time), b.Interface().(time.Time)
	if !ta.Equal(tb) || ta.Location().String() != tb.Location().String() {
		ck.report(path, fmt.Sprintf("differs: original %v, clone %v", ta, tb))
	}
}

// walkHiddenTime compares the fields of a time.Time that reflection can't
// call methods on.
func (ck *cloneCheck) walkHiddenTime(path string, a, b reflect.Value) {
	for i := range a.NumField() {
		fa, fb := a.Field(i), b.Field(i)
		same := false
		if fa.Kind() == reflect.Pointer {
			same = fa.Pointer() == fb.Pointer()
		} else {
			same = fa.Equal(fb)
		}
		if !same {
			ck.report(path, "differs: original and clone hold different times")
			return
		}
	}
}

func (ck *cloneCheck) walkSlice(path string, a, b reflect.Value) {
	if a.IsNil() && b.IsNil() || ck.nilMismatch(path, a, b) {
		return
	}
	if a.Len() != b.Len() {
		ck.report(path, fmt.Sprintf("differs: original has %d elements, clone %d", a.Len(), b.Len()))
		return
	}
	if a.Cap() > 0 && a.Pointer() == b.Pointer() && a.Type().Elem().Size() > 0 {
		ck.report(path, "shares a backing array with the original")
		return
	}
	if !ck.first(a, b) {
		return
	}
	for i := range a.Len() {
		ck.walk(fmt.Sprintf("%s[%d]", path, i), a.Index(i), b.Index(i))
	}
}

func (ck *cloneCheck) walkMap(path string, a, b reflect.Value) {
	if a.IsNil() && b.IsNil() || ck.nilMismatch(path, a, b) {
		return
	}
	if a.Pointer() == b.Pointer() {
		ck.report(path, "shares a map with the original")
		return
	}
	if a.Len() != b.Len() {
		ck.report(path, fmt.Sprintf("differs: original has %d entries, clone %d", a.Len(), b.Len()))
		return
	}
	if !ck.first(a, b) {
		return
	}
	it := a.MapRange()
	for it.Next() {
		key := fmt.Sprintf("%s[%v]", path, it.Key())
		bv := b.MapIndex(it.Key())
		if !bv.IsValid() {
			ck.report(key, "differs: missing from the clone")
			continue
		}
		ck.walk(key, it.Value(), bv)
	}
}

func sameNaN(a, b reflect.Value) bool {
	switch a.Kind() {
	case reflect.Float32, reflect.Float64:
		return math.IsNaN(a.Float()) && math.IsNaN(b.Float())
	case reflect.Complex64, reflect.Complex128:
		return cmplx.IsNaN(a.Complex()) && cmplx.IsNaN(b.Complex())
	default:
		return false
	}
}
