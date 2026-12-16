package run

import "testing"

func TestAStepKeyIsItsBaseOrItsBaseAndATry(t *testing.T) {
	for key, want := range map[string]bool{
		"a": true, "a/2": true, "a/10": true,
		"a/x": false, "ab": false, "a/": false, "a/-1": false, "a/+1": false, "a/2/3": false, "b": false,
	} {
		if got := sameStep(key, "a"); got != want {
			t.Errorf("sameStep(%q, a) = %v, want %v", key, got, want)
		}
	}
}
