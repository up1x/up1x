package semver_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/semver"
)

func mustParse(t *testing.T, s string) semver.Version {
	t.Helper()
	v, err := semver.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func mustParseReq(t *testing.T, s string) semver.Req {
	t.Helper()
	r, err := semver.ParseReq(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestParseKeepsText(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"0.0.0", "1.2.3", "1.0.0-alpha.1", "1.0.0-0.3.7", "1.0.0-x-y-z.--", "1.0.0+20130313144700", "1.0.0-beta+exp.sha.5114f85", "1.0.0+001", "18446744073709551615.0.0"} {
		v, err := semver.Parse(s)
		if err != nil {
			t.Errorf("Parse(%q): %v", s, err)
			continue
		}
		if got := v.String(); got != s {
			t.Errorf("Parse(%q).String() = %q", s, got)
		}
	}
	v := mustParse(t, "1.2.3-rc.1+b5")
	if v.Major != 1 || v.Minor != 2 || v.Patch != 3 || v.Pre != "rc.1" || v.Build != "b5" {
		t.Errorf("Parse(1.2.3-rc.1+b5) = %#v", v)
	}
}

func TestParseRejectsNonStrictVersions(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"", "01.0.0", "1.01.0", "1.0.01", "1.0", "1", "v1.0.0", "1.0.0-01", "1.0.0-", "1.0.0+", "1.0.0-alpha..1",
		"1.0.0+a..b", "18446744073709551616.0.0", " 1.0.0", "1.0.0 ", "1. 0.0", "1.0.0-al_pha", "1.0.0-é", "1.0.0.0", "-1.0.0",
	} {
		if v, err := semver.Parse(s); err == nil {
			t.Errorf("Parse(%q) = %v; want error", s, v)
		}
	}
}

func TestComparePrecedence(t *testing.T) {
	t.Parallel()
	ordered := []string{
		"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11",
		"1.0.0-rc.1", "1.0.0", "1.0.1", "1.1.0", "2.0.0",
	}
	for i := range ordered {
		for j := range ordered {
			a, b := mustParse(t, ordered[i]), mustParse(t, ordered[j])
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := semver.Compare(a, b); got != want {
				t.Errorf("Compare(%s, %s) = %d; want %d", a, b, got, want)
			}
		}
	}
}

func TestCompareIgnoresBuildMetadata(t *testing.T) {
	t.Parallel()
	if c := semver.Compare(mustParse(t, "1.0.0+a"), mustParse(t, "1.0.0+b")); c != 0 {
		t.Errorf("Compare(1.0.0+a, 1.0.0+b) = %d; want 0", c)
	}
}

func TestCompareLongNumericIdentifiers(t *testing.T) {
	t.Parallel()
	a := mustParse(t, "1.0.0-99999999999999999999998")
	b := mustParse(t, "1.0.0-99999999999999999999999")
	if semver.Compare(a, b) != -1 {
		t.Errorf("Compare(%s, %s) != -1", a, b)
	}
}

func TestMatches(t *testing.T) {
	t.Parallel()
	tests := []struct {
		req     string
		match   []string
		nomatch []string
	}{
		{"^1.2.3", []string{"1.2.3", "1.2.4", "1.9.0"}, []string{"1.2.2", "2.0.0", "2.0.0-alpha", "1.3.0-alpha"}},
		{"1.2.3", []string{"1.2.3", "1.9.9"}, []string{"2.0.0", "1.2.2"}},
		{"^0.2.3", []string{"0.2.3", "0.2.9"}, []string{"0.3.0", "0.2.2"}},
		{"^0.0.3", []string{"0.0.3"}, []string{"0.0.4", "0.0.2", "0.1.0"}},
		{"^0.0", []string{"0.0.0", "0.0.9"}, []string{"0.1.0"}},
		{"^0", []string{"0.0.0", "0.9.9"}, []string{"1.0.0"}},
		{"^1", []string{"1.0.0", "1.9.9"}, []string{"2.0.0", "0.9.9"}},
		{"^1.2", []string{"1.2.0", "1.9.0"}, []string{"2.0.0", "1.1.9"}},
		{"~1.2.3", []string{"1.2.3", "1.2.9"}, []string{"1.3.0", "1.2.2"}},
		{"~1.2", []string{"1.2.0", "1.2.9"}, []string{"1.3.0"}},
		{"~1", []string{"1.0.0", "1.9.9"}, []string{"2.0.0"}},
		{"=1.2.3", []string{"1.2.3"}, []string{"1.2.4"}},
		{"=1.2", []string{"1.2.0", "1.2.9"}, []string{"1.3.0"}},
		{">1.2.3", []string{"1.2.4", "2.0.0"}, []string{"1.2.3"}},
		{">1.2", []string{"1.3.0"}, []string{"1.2.9"}},
		{">1", []string{"2.0.0"}, []string{"1.9.9"}},
		{">=1.2", []string{"1.2.0", "3.0.0"}, []string{"1.1.9"}},
		{">=24", []string{"24.0.0", "27.3.1"}, []string{"23.9.9"}},
		{"<1.2.3", []string{"1.2.2", "0.1.0"}, []string{"1.2.3"}},
		{"<1.2", []string{"1.1.9"}, []string{"1.2.0"}},
		{"<=1.2", []string{"1.2.9", "1.0.0"}, []string{"1.3.0"}},
		{">= 1.2, < 1.5", []string{"1.2.0", "1.4.9"}, []string{"1.5.0", "1.1.0"}},
		{"*", []string{"0.0.0", "9.9.9"}, []string{"1.0.0-alpha"}},
		{"1.*", []string{"1.0.0", "1.9.9"}, []string{"2.0.0", "1.0.0-alpha"}},
		{"1.2.*", []string{"1.2.0", "1.2.9"}, []string{"1.3.0"}},
		{"^0.1.0-alpha.1", []string{"0.1.0-alpha.1", "0.1.0-alpha.2", "0.1.0-beta", "0.1.0", "0.1.9"}, []string{"0.1.0-alpha.0", "0.2.0", "0.1.1-alpha.1"}},
		{">=1", []string{"1.0.0"}, []string{"1.0.0-alpha", "2.0.0-rc.1"}},
		{"^0.1.0", []string{"0.1.0"}, []string{"0.1.0-alpha.3"}},
	}
	for _, tt := range tests {
		r := mustParseReq(t, tt.req)
		for _, s := range tt.match {
			if !r.Matches(mustParse(t, s)) {
				t.Errorf("%q does not match %s", tt.req, s)
			}
		}
		for _, s := range tt.nomatch {
			if r.Matches(mustParse(t, s)) {
				t.Errorf("%q matches %s", tt.req, s)
			}
		}
	}
}

func TestCheckExplainsThePrereleaseRule(t *testing.T) {
	t.Parallel()
	err := mustParseReq(t, "^0.1.0").Check(mustParse(t, "0.1.0-alpha.3"))
	var mismatch *semver.MismatchError
	if !errors.As(err, &mismatch) || !mismatch.Prerelease {
		t.Fatalf("Check = %v; want *MismatchError with Prerelease", err)
	}
	if !strings.Contains(err.Error(), "^0.1.0-alpha.3") {
		t.Errorf("message %q does not suggest a pre-release requirement", err)
	}

	err = mustParseReq(t, "^0.2.0").Check(mustParse(t, "0.1.0-alpha.3"))
	if !errors.As(err, &mismatch) || mismatch.Prerelease {
		t.Errorf("Check = %v; want *MismatchError without Prerelease", err)
	}
	if err := mustParseReq(t, "^0.1.0-alpha.1").Check(mustParse(t, "0.1.0-alpha.3")); err != nil {
		t.Errorf("Check = %v; want nil", err)
	}
}

func TestParseReqRejects(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"", " ", "^1.2.3+build", "1.2.3+b", "!1.2", "=>1.2", "1.2,", ",1.2", "1.2,,1.3", "1.2 1.3", "*, <2", "<2, *", "^*",
		"1.*.3", "01.2", "1.2-alpha", "\t1.2", "1.2.3.4", "~>1.2", strings.Repeat("1,", 32) + "1",
	} {
		if r, err := semver.ParseReq(s); err == nil {
			t.Errorf("ParseReq(%q) = %v; want error", s, r)
		}
	}
	if _, err := semver.ParseReq(strings.Repeat("1,", 31) + "1"); err != nil {
		t.Errorf("32 comparators: %v", err)
	}
}

func TestReqString(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"1.2":            "^1.2",
		">= 1.2 ,<1.5":   ">=1.2, <1.5",
		"1.*":            "1.*",
		"1.*.*":          "1.*",
		"1.2.*":          "1.2.*",
		">=1.*":          ">=1",
		" * ":            "*",
		"~0.1.0-alpha.1": "~0.1.0-alpha.1",
		"=1.2.3, <=2":    "=1.2.3, <=2",
	}
	for in, want := range tests {
		if got := mustParseReq(t, in).String(); got != want {
			t.Errorf("ParseReq(%q).String() = %q; want %q", in, got, want)
		}
	}
	if got := (semver.Req{}).String(); got != "*" {
		t.Errorf("zero Req = %q; want *", got)
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{"1.2.3", "1.0.0-alpha.1+b", "0.0.0-0", "1.0.0-x.7.z.92", "01.0.0"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v, err := semver.Parse(s)
		if err != nil {
			return
		}
		if v.String() != s {
			t.Fatalf("Parse(%q).String() = %q", s, v.String())
		}
		w, err := semver.Parse(v.String())
		if err != nil || w != v {
			t.Fatalf("Parse(String()) = %v, %v; want %v", w, err, v)
		}
	})
}

func FuzzCompare(f *testing.F) {
	f.Add("1.0.0-alpha", "1.0.0-alpha.1", "1.0.0")
	f.Add("1.0.0-beta.11", "1.0.0-beta.2", "1.0.0-rc.1+b")
	f.Fuzz(func(t *testing.T, sa, sb, sc string) {
		a, err1 := semver.Parse(sa)
		b, err2 := semver.Parse(sb)
		c, err3 := semver.Parse(sc)
		if err1 != nil || err2 != nil || err3 != nil {
			return
		}
		if semver.Compare(a, b) != -semver.Compare(b, a) {
			t.Fatalf("Compare(%s, %s) is not antisymmetric", a, b)
		}
		if semver.Compare(a, b) <= 0 && semver.Compare(b, c) <= 0 && semver.Compare(a, c) > 0 {
			t.Fatalf("Compare is not transitive for %s, %s, %s", a, b, c)
		}
	})
}

func FuzzParseReq(f *testing.F) {
	for _, s := range []string{"^1.2", ">= 1.2, < 1.5", "1.*", "*", "~0.1.0-alpha.1", "=1.2.3"} {
		f.Add(s, "1.2.3")
	}
	f.Fuzz(func(t *testing.T, s, vs string) {
		r, err := semver.ParseReq(s)
		if err != nil {
			return
		}
		again, err := semver.ParseReq(r.String())
		if err != nil || again.String() != r.String() {
			t.Fatalf("ParseReq(%q) = %q, %v; want %q", r.String(), again.String(), err, r.String())
		}
		if v, err := semver.Parse(vs); err == nil && r.Matches(v) != again.Matches(v) {
			t.Fatalf("%q and %q disagree on %s", r, again, v)
		}
	})
}
