package sdk

import "testing"

func TestExactNumbers(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		"0": true, "-0": true, "0.0": true, "42": true, "100": true, "0.1": true, "0.10": true, "1e2": true, "1.5": true, "-1.50E+1": true,
		"9007199254740991": true, "-9007199254740991": true,
		"9007199254740992": false, "9007199254740993": false, "1e20": false,
		"0.10000000000000001": false, "1e400": false, "1e-400": false, "1e-99999999": false, "1e99999999": false,
	} {
		if got := ExactNumber(text); got != want {
			t.Errorf("ExactNumber(%s) = %v, want %v", text, got, want)
		}
	}
}
