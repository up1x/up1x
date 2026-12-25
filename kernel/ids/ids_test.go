package ids_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/up1x/up1x/kernel/ids"
)

// Test ids with deliberate overlaps:
// a and b share their first eight hex digits;
// a and c share their last eight hex digits;
// e ends with the first eight hex digits of a.
const (
	a = "019b2f3a-1c2d-7e4f-8a1b-00003f9c2e7a"
	b = "019b2f3a-77aa-7bbb-9ccc-0000deadbeef"
	c = "019b2f40-0000-7000-a000-11113f9c2e7a"
	d = "02c4e1d0-5555-7666-b777-88889999aaaa"
	e = "03000000-0000-7000-8000-0000019b2f3a"
)

var all = []string{a, b, c, d, e}

func TestValid(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{"canonical version 7", a, true},
		{"uppercase", strings.ToUpper(a), false},
		{"braces", "{" + a + "}", false},
		{"urn", "urn:uuid:" + a, false},
		{"without dashes", strings.ReplaceAll(a, "-", ""), false},
		{"version 4", "019b2f3a-1c2d-4e4f-8a1b-00003f9c2e7a", false},
		{"reserved variant", "019b2f3a-1c2d-7e4f-ca1b-00003f9c2e7a", false},
		{"ncs variant", "019b2f3a-1c2d-7e4f-7a1b-00003f9c2e7a", false},
		{"nil", "00000000-0000-0000-0000-000000000000", false},
		{"max", "ffffffff-ffff-ffff-ffff-ffffffffffff", false},
		{"empty", "", false},
		{"too long", a + "0", false},
		{"too short", a[:35], false},
		{"not hex", a[:35] + "g", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ids.Valid(tt.in); got != tt.want {
				t.Errorf("Valid(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestNewIsValidAndIncreasing(t *testing.T) {
	t.Parallel()
	prev := ""
	for range 1000 {
		id := ids.New()
		if !ids.Valid(id) {
			t.Fatalf("New() = %q, not valid", id)
		}
		if id <= prev {
			t.Fatalf("New() = %q after %q, want increasing", id, prev)
		}
		prev = id
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ref  string
		set  []string
		want string
	}{
		{"full id", a, all, a},
		{"full id uppercase", strings.ToUpper(a), all, a},
		{"full id without dashes", strings.ReplaceAll(a, "-", ""), all, a},
		{"tail of eight", "9999aaaa", all, d},
		{"tail of six", "99aaaa", all, d},
		{"longer tail separates shared tail", "03f9c2e7a", all, a},
		{"unique head", "02c4", all, d},
		{"head across a dash", "019b2f3a-1c", all, a},
		{"duplicates in set", "02c4", []string{d, d}, d},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ids.Resolve(tt.ref, tt.set)
			if err != nil || got != tt.want {
				t.Errorf("Resolve(%q) = %q, %v; want %q", tt.ref, got, err, tt.want)
			}
		})
	}
}

func TestResolveAmbiguous(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ref  string
		want []string
	}{
		{"shared head", "0", all},
		{"shared tail", "3f9c2e7a", []string{a, c}},
		{"head of two and tail of another", "019b2f3a", []string{a, b, e}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := ids.Resolve(tt.ref, all)
			var amb *ids.AmbiguousError
			if !errors.As(err, &amb) {
				t.Fatalf("Resolve(%q) error = %v, want *AmbiguousError", tt.ref, err)
			}
			want := slices.Sorted(slices.Values(tt.want))
			if !slices.Equal(amb.Candidates, want) {
				t.Errorf("candidates = %v, want %v", amb.Candidates, want)
			}
		})
	}
}

func TestResolveErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ref  string
		set  []string
		want error
	}{
		{"tail shorter than minimum", "9aaaa", all, ids.ErrNotFound},
		{"unknown full id", "0fffffff-ffff-7fff-bfff-ffffffffffff", all, ids.ErrNotFound},
		{"empty set", "02c4", nil, ids.ErrNotFound},
		{"empty", "", all, ids.ErrInvalidRef},
		{"only dashes", "---", all, ids.ErrInvalidRef},
		{"not hex", "xyz", all, ids.ErrInvalidRef},
		{"type prefix", "run/3f9c2e7a", all, ids.ErrInvalidRef},
		{"longer than an id", strings.ReplaceAll(a, "-", "") + "0", all, ids.ErrInvalidRef},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ids.Resolve(tt.ref, tt.set)
			if !errors.Is(err, tt.want) {
				t.Errorf("Resolve(%q) = %q, %v; want error %v", tt.ref, got, err, tt.want)
			}
		})
	}
}

func TestShort(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		id   string
		set  []string
		want string
	}{
		{"unique tail", d, all, "9999aaaa"},
		{"unique tail with set not containing id", d, nil, "9999aaaa"},
		{"another unique tail", b, all, "deadbeef"},
		{"tail shared with c", a, all, "03f9c2e7a"},
		{"tail shared with a", c, all, "13f9c2e7a"},
		{"tail equal to head of a", e, all, "0019b2f3a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ids.Short(tt.id, tt.set); got != tt.want {
				t.Errorf("Short(%q) = %q, want %q", tt.id, got, tt.want)
			}
		})
	}
}

func FuzzResolve(f *testing.F) {
	for _, seed := range []string{a, strings.ToUpper(e), "019b2f3a", "3f9c2e7a", "02c4", "99aaaa", "", "-", "zz", "run/0"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, ref string) {
		got, err := ids.Resolve(ref, all)
		var amb *ids.AmbiguousError
		switch {
		case err == nil:
			if !slices.Contains(all, got) {
				t.Fatalf("Resolve(%q) = %q, not in set", ref, got)
			}
			if again, err := ids.Resolve(got, all); err != nil || again != got {
				t.Fatalf("Resolve(%q) = %q, %v; want the id itself", got, again, err)
			}
		case errors.As(err, &amb):
			if len(amb.Candidates) < 2 || !slices.IsSorted(amb.Candidates) {
				t.Fatalf("Resolve(%q) candidates = %v, want two or more sorted", ref, amb.Candidates)
			}
			if len(slices.Compact(slices.Clone(amb.Candidates))) != len(amb.Candidates) {
				t.Fatalf("Resolve(%q) candidates = %v, has duplicates", ref, amb.Candidates)
			}
			for _, id := range amb.Candidates {
				if !slices.Contains(all, id) {
					t.Fatalf("Resolve(%q) candidate %q not in set", ref, id)
				}
			}
		case errors.Is(err, ids.ErrNotFound), errors.Is(err, ids.ErrInvalidRef):
		default:
			t.Fatalf("Resolve(%q) error = %v", ref, err)
		}
	})
}

// FuzzShortResolvesBack builds sets of version 7 ids from fuzz bytes and
// checks that every short form leads back to its own id.
func FuzzShortResolvesBack(f *testing.F) {
	var seed []byte
	for _, id := range all {
		u := uuid.MustParse(id)
		seed = append(seed, u[:]...)
	}
	f.Add(seed)
	f.Fuzz(func(t *testing.T, data []byte) {
		var set []string
		for len(data) >= 16 {
			var u uuid.UUID
			copy(u[:], data[:16])
			data = data[16:]
			u[6] = u[6]&0x0f | 0x70
			u[8] = u[8]&0x3f | 0x80
			set = append(set, u.String())
		}
		for _, id := range set {
			short := ids.Short(id, set)
			if len(short) < ids.ShortLen {
				t.Fatalf("Short(%q) = %q, shorter than %d", id, short, ids.ShortLen)
			}
			if got, err := ids.Resolve(short, set); err != nil || got != id {
				t.Fatalf("Resolve(Short(%q) = %q) = %q, %v", id, short, got, err)
			}
		}
	})
}

func TestTimeIsWhenTheIDWasMade(t *testing.T) {
	before := time.Now().Truncate(time.Millisecond)
	got, ok := ids.Time(ids.New())
	if !ok || got.Before(before) || got.After(time.Now()) {
		t.Errorf("Time = %v, %v, want now", got, ok)
	}
	if got, ok := ids.Time("017f22e2-79b0-7cc3-98c4-dc0c0c07398f"); !ok || got.UnixMilli() != 0x017f22e279b0 {
		t.Errorf("Time = %v, %v, want the time in the id", got, ok)
	}
	for _, id := range []string{"", "x", "c232ab00-9414-41ec-b3c8-9f6bdeced846"} {
		if _, ok := ids.Time(id); ok {
			t.Errorf("Time(%q) is a time, want none", id)
		}
	}
}
