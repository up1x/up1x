package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/up1x/up1x/sdk"
)

// fields are the fields of each type of Source that up1x runs, besides
// type.
var fields = map[string][]string{
	"cron": {"schedule", "timezone", "missed", "concurrency"},
	"file": {"path", "interval"},
	"poll": {"url", "interval"},
}

// The shortest intervals, so that a source does not spin.
const (
	minFileInterval = 100 * time.Millisecond
	minPollInterval = time.Second
)

// validate answers object/validate for a Source.
func validate(_ context.Context, o sdk.Object, _ []sdk.ValidateRef) ([]sdk.Problem, error) {
	return check(o.Spec), nil
}

// check returns what is wrong with the spec of a Source beyond its schema.
func check(spec map[string]any) []sdk.Problem {
	typ, _ := spec["type"].(string)
	switch typ {
	case "webhook":
		return []sdk.Problem{{Field: "/spec/type", Message: "a Source of type webhook needs up1x serve, which this version does not have yet"}}
	case "logtail", "mqtt", "chat", "email":
		return []sdk.Problem{{Field: "/spec/type", Message: "a Source of type " + typ + " is not supported yet"}}
	}
	allowed, ok := fields[typ]
	if !ok {
		return []sdk.Problem{{Field: "/spec/type", Message: fmt.Sprintf("unknown type %q", typ)}}
	}
	var out []sdk.Problem
	add := func(field, format string, args ...any) {
		out = append(out, sdk.Problem{Field: "/spec/" + field, Message: fmt.Sprintf(format, args...)})
	}
	for _, f := range slices.Sorted(maps.Keys(spec)) {
		if f != "type" && !slices.Contains(allowed, f) {
			add(f, "%s is not a field of a Source of type %s, which has %s", f, typ, strings.Join(allowed, ", "))
		}
	}
	switch typ {
	case "cron":
		s, _ := spec["schedule"].(string)
		if _, err := parseSchedule(s); err != nil {
			add("schedule", "%v", err)
		}
		if spec["concurrency"] == "replace" {
			add("concurrency", "concurrency replace is not supported yet; use forbid or allow")
		}
		if tz, _ := spec["timezone"].(string); tz != "" {
			if _, err := time.LoadLocation(tz); err != nil {
				add("timezone", "unknown time zone %q", tz)
			}
		}
	case "file":
		if p, _ := spec["path"].(string); !strings.HasPrefix(p, "/") {
			add("path", "a Source of type file needs the absolute path of the file")
		}
		checkInterval(spec, minFileInterval, add)
	case "poll":
		if u, _ := spec["url"].(string); !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			add("url", "a Source of type poll needs an http or https URL")
		}
		checkInterval(spec, minPollInterval, add)
	}
	return out
}

func checkInterval(spec map[string]any, least time.Duration, add func(field, format string, args ...any)) {
	s, ok := spec["interval"].(string)
	if !ok {
		return
	}
	d, err := time.ParseDuration(s)
	switch {
	case err != nil:
		add("interval", "interval %q is not a duration such as 30s or 5m", s)
	case d < least:
		add("interval", "interval %s is shorter than %s", s, least)
	}
}
