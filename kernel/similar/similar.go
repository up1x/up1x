// Package similar finds the name that a mistyped one stands for.
package similar

import (
	"strconv"
	"strings"
)

// Name returns the one of names that text is likely a mistyped form of, or "" when
// none is close, or two are as close as each other. Letters count the same in
// upper and lower case.
func Name(text string, names []string) string {
	text = strings.ToLower(text)
	best, at := "", most(text)+1
	for _, n := range names {
		switch d := distance(text, strings.ToLower(n)); {
		case d < at:
			best, at = n, d
		case d == at && !strings.EqualFold(n, best):
			best = ""
		}
	}
	return best
}

// most returns how many letters of text may be wrong: one of three, and at most
// three, so that a short name is not taken for any other short one.
func most(text string) int { return min(len([]rune(text))/3, 3) }

// distance returns how many letters to add, drop, change, or swap with the next
// one, make b of a.
func distance(a, b string) int {
	x, y := []rune(a), []rune(b)
	// before, last and row are the distances from the starts of x that end two
	// letters before, one before, and at the letter looked at.
	before, last := make([]int, len(y)+1), make([]int, len(y)+1)
	for j := range last {
		last[j] = j
	}
	for i := range x {
		row := make([]int, len(y)+1)
		row[0] = i + 1
		for j := range y {
			cost := 1
			if x[i] == y[j] {
				cost = 0
			}
			row[j+1] = min(last[j+1]+1, row[j]+1, last[j]+cost)
			if i > 0 && j > 0 && x[i] == y[j-1] && x[i-1] == y[j] {
				row[j+1] = min(row[j+1], before[j-1]+1)
			}
		}
		before, last = last, row
	}
	return last[len(y)]
}

// Suggest returns what an error about text, which is none of names, ends with:
// ; did you mean "image"?, or nothing when Name finds none.
func Suggest(text string, names []string) string {
	if n := Name(text, names); n != "" {
		return "; did you mean " + strconv.Quote(n) + "?"
	}
	return ""
}
