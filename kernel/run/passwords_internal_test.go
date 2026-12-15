package run

import (
	"slices"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/secret"
)

// cleared reports whether every byte of v is zero.
func cleared(v secret.Value) bool {
	return !slices.ContainsFunc(v.Bytes(), func(c byte) bool { return c != 0 })
}

func TestPasswordsAreClearedFromMemoryOnceDropped(t *testing.T) {
	t.Parallel()
	p := NewPasswords()
	now := time.Now()
	held := secret.NewValue([]byte("answer-1"))
	p.hold("in-1", "run-1", held)
	given, _ := p.answer("in-1")
	// The cache keeps a copy of its own, which the end of the Run leaves.
	p.put("key", given, now, time.Minute)
	p.forget("run-1")
	if !cleared(held) {
		t.Error("the answer of an ended Run is still in memory")
	}
	if cleared(given) {
		t.Error("forget cleared a copy that answer gave")
	}
	if v, ok := p.cached("key", now); !ok || string(v.Bytes()) != "answer-1" {
		t.Fatalf("cached = %q, %t; want the password the cache kept", v.Bytes(), ok)
	}

	dropped := secret.NewValue([]byte("answer-2"))
	p.hold("in-2", "run-2", dropped)
	p.drop("in-2")
	if !cleared(dropped) {
		t.Error("a dropped answer is still in memory")
	}

	// A password the cache replaces or lets expire is cleared too.
	p.put("key", secret.NewValue([]byte("first")), now, time.Minute)
	first := p.cache["key"].value
	p.put("key", secret.NewValue([]byte("second")), now, time.Minute)
	if !cleared(first) {
		t.Error("a replaced password of the cache is still in memory")
	}
	second := p.cache["key"].value
	p.expire(now.Add(time.Hour))
	if !cleared(second) || p.Cached() != 0 {
		t.Errorf("an expired password of the cache is still in memory, or still cached (%d)", p.Cached())
	}
}
