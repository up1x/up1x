package principal

import (
	"slices"
	"strings"
)

// marker is an environment variable that an AI coding tool sets for the
// commands it runs. With value, the variable must hold exactly that value;
// without, any value but the empty one counts.
type marker struct {
	name  string
	value string
}

// markers lists the agent markers. Each name is a whole variable name, never
// a prefix, so that a variable a user sets to configure a tool does not mark
// the user's own terminal as an agent.
var markers = []marker{
	{name: "UP1X_AGENT", value: "1"},
	{name: "AI_AGENT"},
	{name: "CLAUDECODE", value: "1"},
	{name: "GEMINI_CLI", value: "1"},
	{name: "CURSOR_AGENT", value: "1"},
}

// Markers returns the sorted names of the agent markers present in env,
// given as KEY=value entries such as those of os.Environ.
func Markers(env []string) []string {
	var found []string
	for _, e := range env {
		k, v, ok := strings.Cut(e, "=")
		if !ok || v == "" {
			continue
		}
		for _, m := range markers {
			if k == m.name && (m.value == "" || v == m.value) && !slices.Contains(found, k) {
				found = append(found, k)
			}
		}
	}
	slices.Sort(found)
	return found
}
