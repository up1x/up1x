package run

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/plugin"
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

func TestAPasswordCallThatComesAfterTheInvokeIsRefused(t *testing.T) {
	t.Parallel()
	iv := &Invoker{passwords: NewPasswords(), opts: InvokerOptions{Now: time.Now}, tokens: map[string]*binding{}}
	g := &grant{password: true, from: PasswordFromInput, cacheKey: "k", cacheTTL: time.Minute, value: secret.NewValue([]byte("pw"))}
	b := &binding{run: "r", token: "tok", privilege: g}
	iv.tokens["tok"] = b
	accepted := func() error {
		_, err := iv.privilegeAccepted(nil, plugin.PrivilegeAcceptedParams{RunToken: "tok"})
		return err
	}
	// Calls that come while the invoke ends get the password whole or
	// nothing, and the cache never a cleared one.
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if text, err := b.givePassword(secret.Value{}, false); err == nil && text != "pw" {
				t.Errorf("givePassword = %q while the invoke ends", text)
			}
			_ = accepted()
		})
	}
	wg.Go(b.closePrivilege)
	wg.Wait()
	if v, ok := iv.passwords.cached("k", time.Now()); ok && string(v.Bytes()) != "pw" {
		t.Errorf("cached %q, want the password or nothing", v.Bytes())
	}
	if _, err := b.givePassword(secret.Value{}, false); err == nil {
		t.Error("secret/resolve after the invoke ended gives a password")
	}
	fromSecret := secret.NewValue([]byte("from-the-secret"))
	if _, err := b.givePassword(fromSecret, true); err == nil || !cleared(fromSecret) {
		t.Errorf("a value read from a Secret after the invoke ended: %v, cleared %t", err, cleared(fromSecret))
	}
	if err := accepted(); err == nil {
		t.Error("privilege/accepted after the invoke ended is taken")
	}
	if !cleared(g.value) {
		t.Error("the password of the invoke is still in memory")
	}
}
