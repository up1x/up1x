package events

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// schedule is a parsed cron schedule: the values each field allows.
type schedule struct {
	seconds, minutes, hours, days, months, weekdays [61]bool
	// anyDay and anyWeekday are true for a day field written *: a day then
	// matches when the other day field does, as in cron.
	anyDay, anyWeekday bool
	// step is the smallest unit of the schedule: a second or a minute.
	step time.Duration
}

// parseSchedule parses five fields, minute hour day-of-month month
// day-of-week, or six with seconds first. A field is *, a number, a range
// a-b, any of them with a step /n, or a list of these split by commas.
// Day-of-week 0 and 7 are both Sunday.
func parseSchedule(s string) (*schedule, error) {
	f := strings.Fields(s)
	sc := &schedule{step: time.Minute}
	switch len(f) {
	case 5:
		sc.seconds[0] = true
	case 6:
		sc.step = time.Second
		if err := parseField(f[0], 0, 59, &sc.seconds); err != nil {
			return nil, fmt.Errorf("seconds: %w", err)
		}
		f = f[1:]
	default:
		return nil, fmt.Errorf("schedule %q has %d fields, want 5 (minute hour day-of-month month day-of-week) or 6 with seconds first", s, len(f))
	}
	for _, p := range []struct {
		name     string
		text     string
		min, max int
		to       *[61]bool
	}{
		{"minute", f[0], 0, 59, &sc.minutes},
		{"hour", f[1], 0, 23, &sc.hours},
		{"day-of-month", f[2], 1, 31, &sc.days},
		{"month", f[3], 1, 12, &sc.months},
		{"day-of-week", f[4], 0, 7, &sc.weekdays},
	} {
		if err := parseField(p.text, p.min, p.max, p.to); err != nil {
			return nil, fmt.Errorf("%s: %w", p.name, err)
		}
	}
	if sc.weekdays[7] {
		sc.weekdays[0] = true
	}
	sc.anyDay, sc.anyWeekday = f[2] == "*", f[4] == "*"
	return sc, nil
}

func parseField(text string, lo, hi int, to *[61]bool) error {
	for part := range strings.SplitSeq(text, ",") {
		rng, stepText, stepped := strings.Cut(part, "/")
		step := 1
		if stepped {
			n, err := strconv.Atoi(stepText)
			if err != nil || n < 1 {
				return fmt.Errorf("step %q is not a positive number", stepText)
			}
			step = n
		}
		from, upto := lo, hi
		if rng != "*" {
			a, b, isRange := strings.Cut(rng, "-")
			var err error
			if from, err = strconv.Atoi(a); err != nil {
				return fmt.Errorf("%q is not a number", a)
			}
			upto = from
			if isRange {
				if upto, err = strconv.Atoi(b); err != nil {
					return fmt.Errorf("%q is not a number", b)
				}
			} else if stepped {
				upto = hi
			}
		}
		if from < lo || upto > hi || from > upto {
			return fmt.Errorf("%q is outside %d-%d", part, lo, hi)
		}
		for v := from; v <= upto; v += step {
			to[v] = true
		}
	}
	return nil
}

// next returns the first time of the schedule after t, in loc, or the zero
// time when there is none within five years. The schedule is of the wall
// clock of loc: a time in the hour that a change to summer time skips
// comes once, at the first instant after it, and a time in the hour that a
// change back repeats comes once, the first time.
func (sc *schedule) next(t time.Time, loc *time.Location) time.Time {
	w := wall(t.In(loc))
	for {
		if w = sc.nextWall(w); w.IsZero() {
			return w
		}
		at := time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), 0, loc)
		if got := wall(at); !got.Equal(w) {
			// w is in a gap, and at is on one side of it: the first
			// instant after it is the change of zone next to at.
			start, end := at.ZoneBounds()
			at = start
			if got.Before(w) {
				at = end
			}
		}
		if at.After(t) {
			return at
		}
	}
}

// wall returns the wall clock of t as a time in UTC, which has no gaps and
// no repeats.
func wall(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
}

// nextWall returns the first wall clock of the schedule after w, a wall
// clock in UTC, or the zero time when there is none within five years.
func (sc *schedule) nextWall(w time.Time) time.Time {
	t := w.Truncate(sc.step).Add(sc.step)
	end := t.AddDate(5, 0, 0)
	for t.Before(end) {
		y, mo, d := t.Date()
		switch {
		case !sc.months[mo]:
			t = time.Date(y, mo+1, 1, 0, 0, 0, 0, time.UTC)
		case !sc.dayMatches(t):
			t = time.Date(y, mo, d+1, 0, 0, 0, 0, time.UTC)
		case !sc.hours[t.Hour()]:
			t = time.Date(y, mo, d, t.Hour()+1, 0, 0, 0, time.UTC)
		case !sc.minutes[t.Minute()]:
			t = t.Truncate(time.Minute).Add(time.Minute)
		case !sc.seconds[t.Second()]:
			t = t.Add(time.Second)
		default:
			return t
		}
	}
	return time.Time{}
}

func (sc *schedule) dayMatches(t time.Time) bool {
	day, weekday := sc.days[t.Day()], sc.weekdays[t.Weekday()]
	switch {
	case sc.anyDay && sc.anyWeekday:
		return true
	case sc.anyDay:
		return weekday
	case sc.anyWeekday:
		return day
	}
	return day || weekday
}

// onTime is how late a time of the schedule may come and still count as on
// time, not missed.
const onTime = time.Minute

// maxMissed bounds the missed times that runAll emits: the last ones.
const maxMissed = 100

// due returns, of the times of the schedule after last up to now, those
// to be emitted under missed, and the latest of them all, emitted or not,
// or the zero time when there is none. The latest counts as on time when it
// is less than onTime late; every other is missed.
func (sc *schedule) due(last, now time.Time, loc *time.Location, missed string) (emit []time.Time, latest time.Time) {
	want := 1
	if missed == "runAll" {
		want = maxMissed
	}
	all := sc.lastTimes(last, now, loc, want)
	if len(all) == 0 {
		return nil, time.Time{}
	}
	latest = all[len(all)-1]
	switch {
	case missed == "runAll":
		return all, latest
	case missed == "runOnce", now.Sub(latest) < onTime:
		return []time.Time{latest}, latest
	}
	return nil, latest
}

// lastTimes returns the last want times of the schedule after last up to
// now, oldest first. It looks back from now over a window that doubles
// until it holds want times or reaches last, so that a cursor far in the
// past costs no walk over every time since.
func (sc *schedule) lastTimes(last, now time.Time, loc *time.Location, want int) []time.Time {
	span := now.Sub(last)
	for d := sc.step; ; d *= 2 {
		from := now.Add(-d)
		if d <= 0 || d >= span {
			from = last
		}
		var all []time.Time
		for t := sc.next(from, loc); !t.IsZero() && !t.After(now); t = sc.next(t, loc) {
			all = append(all, t)
			if len(all) > want {
				all = all[1:]
			}
		}
		if len(all) >= want || from.Equal(last) {
			return all
		}
	}
}

// runCron emits an event at each time of the schedule. Its cursor is the
// last time it handled, emitted or skipped, so that after a restart it
// knows which times were missed; the id of an event is the uid of the
// Source and its time.
func runCron(ctx context.Context, s *source, spec map[string]any) error {
	text, _ := spec["schedule"].(string)
	sc, err := parseSchedule(text)
	if err != nil {
		return err
	}
	loc := time.Local
	if tz, _ := spec["timezone"].(string); tz != "" {
		if loc, err = time.LoadLocation(tz); err != nil {
			return err
		}
	}
	missed, _ := spec["missed"].(string)
	concurrency, _ := spec["concurrency"].(string)
	if concurrency == "" {
		concurrency = "forbid"
	}
	last, err := time.Parse(time.RFC3339, s.cursor)
	if err != nil {
		if s.cursor != "" {
			s.warn(fmt.Errorf("cursor %q is no time; starting from now", s.cursor))
		}
		// The first start: nothing was missed.
		last = time.Now()
		if err := s.keep(ctx, stamp(last)); err != nil {
			s.warn(err)
		}
	}
	for {
		if err := cronStep(ctx, s, sc, loc, missed, concurrency, &last); err != nil {
			s.warn(err)
			if !sleep(ctx, time.Second) {
				return nil
			}
			continue
		}
		n := sc.next(last, loc)
		if n.IsZero() {
			<-ctx.Done()
			return nil
		}
		if !sleep(ctx, time.Until(n)) {
			return nil
		}
	}
}

// cronStep emits what is due after *last, and moves *last to the latest
// time handled.
func cronStep(ctx context.Context, s *source, sc *schedule, loc *time.Location, missed, concurrency string, last *time.Time) error {
	times, latest := sc.due(*last, time.Now(), loc, missed)
	for _, t := range times {
		at := stamp(t)
		if err := s.emit(ctx, typeCron, s.id(at), t, map[string]any{"scheduledTime": at, "concurrency": concurrency}, at); err != nil {
			return err
		}
		*last = t
	}
	if !latest.IsZero() && latest.After(*last) {
		if err := s.keep(ctx, stamp(latest)); err != nil {
			return err
		}
		*last = latest
	}
	return nil
}

// stamp writes t as a cursor and an id: RFC 3339 in UTC, to the second.
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }
