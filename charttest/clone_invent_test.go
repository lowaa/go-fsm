package charttest

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// inventing is a context whose Clone makes up values the original doesn't
// have: a pointer and an interface that are nil in the original.
type inventing struct {
	P *int
	I any
}

func (inventing) Clone() inventing {
	n := 1
	return inventing{P: &n, I: "made up"}
}

func TestDeepCloneFindsAValueTheCloneInvented(t *testing.T) {
	f := &fakeTB{}
	assert.False(t, AssertDeepClone(f, inventing{}))
	assert.Contains(t, f.all(), "P: differs: original nil is true, clone nil is false")
	assert.Contains(t, f.all(), "I: differs: original nil is true, clone nil is false")
}
