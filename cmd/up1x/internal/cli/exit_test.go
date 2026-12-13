package cli

import "testing"

func TestTheExitCodeOfManyRunsIsTheMostPressing(t *testing.T) {
	for _, tc := range []struct {
		codes []int
		want  int
	}{
		{nil, ExitSucceeded},
		{[]int{ExitSucceeded, ExitSucceeded}, ExitSucceeded},
		{[]int{ExitAwaiting, ExitFailed}, ExitFailed},
		{[]int{ExitFailed, ExitAwaiting}, ExitFailed},
		{[]int{ExitEnded, ExitAwaiting}, ExitEnded},
		{[]int{ExitDenied, ExitUnknown}, ExitUnknown},
		{[]int{ExitUsage, ExitFailed}, ExitUsage},
	} {
		if got := worst(tc.codes); got != tc.want {
			t.Errorf("worst(%v) = %d, want %d", tc.codes, got, tc.want)
		}
	}
}
