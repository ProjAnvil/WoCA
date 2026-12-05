// Package scheduled holds the durable scheduled-task machinery: cron spec
// parsing (shared with the in-memory session scheduler), the task service,
// and its storage backends.
package scheduled

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// NextHorizon bounds the next-fire minute scan. Ten years covers every
// real-world gap between matching dates (the rarest sane spec, February
// 29th, recurs at most eight years apart) while ordinary schedules match
// within days and never approach the bound.
const NextHorizon = 10 * 365 * 24 * time.Hour

// SpecOnce marks a one-shot task: it fires once at DueAt and then stays
// disabled (the row is kept for the panel's history).
const SpecOnce = "@once"

// Matcher matches a 5-field cron expression against a time (minute
// granularity, local time).
type Matcher struct {
	fields [5]map[int]bool
	// bothDayFields tracks the Vixie rule: when day-of-month and day-of-week
	// are both restricted (neither is "*"), a time matches when EITHER field
	// matches instead of both (see Matches).
	bothDayFields bool
}

// ParseCron parses a 5-field cron expression (minute hour day-of-month month
// day-of-week, local time).
func ParseCron(spec string) (Matcher, error) {
	fields := strings.Fields(spec)
	if len(fields) != 5 {
		return Matcher{}, fmt.Errorf("cron: expected 5 fields (min hour dom month dow), got %d in %q", len(fields), spec)
	}
	bounds := [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 6}}
	var m Matcher
	for i, f := range fields {
		set, err := parseCronField(f, bounds[i][0], bounds[i][1])
		if err != nil {
			return Matcher{}, err
		}
		m.fields[i] = set
	}
	m.bothDayFields = fields[2] != "*" && fields[4] != "*"
	return m, nil
}

func parseCronField(field string, min, max int) (map[int]bool, error) {
	set := map[int]bool{}
	for part := range strings.SplitSeq(field, ",") {
		step := 1
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			n, err := strconv.Atoi(part[idx+1:])
			if err != nil || n < 1 {
				return nil, fmt.Errorf("cron: invalid step in %q", field)
			}
			step = n
			part = part[:idx]
		}
		lo, hi := min, max
		switch {
		case part == "*" || part == "":
		case strings.Contains(part, "-"):
			loS, hiS, _ := strings.Cut(part, "-")
			a, errA := strconv.Atoi(loS)
			b, errB := strconv.Atoi(hiS)
			if errA != nil || errB != nil {
				return nil, fmt.Errorf("cron: invalid range %q", part)
			}
			lo, hi = a, b
		default:
			n, err := strconv.Atoi(part)
			if err != nil {
				return nil, fmt.Errorf("cron: invalid value %q", part)
			}
			lo, hi = n, n
		}
		if lo < min || hi > max || lo > hi {
			return nil, fmt.Errorf("cron: %q out of range %d-%d", field, min, max)
		}
		for v := lo; v <= hi; v += step {
			set[v] = true
		}
	}
	if len(set) == 0 {
		return nil, fmt.Errorf("cron: empty field %q", field)
	}
	return set, nil
}

// Matches reports whether t satisfies the expression.
func (m Matcher) Matches(t time.Time) bool {
	if !m.fields[0][t.Minute()] || !m.fields[1][t.Hour()] || !m.fields[3][int(t.Month())] {
		return false
	}
	// Vixie cron: with both day fields restricted, either one matching is
	// enough; otherwise both must match.
	if m.bothDayFields {
		return m.fields[2][t.Day()] || m.fields[4][int(t.Weekday())]
	}
	return m.fields[2][t.Day()] && m.fields[4][int(t.Weekday())]
}

// Next returns the first matching minute strictly after `after`, scanning
// minute by minute in local time up to horizon; ok=false when no matching
// minute exists within the horizon (e.g. "0 0 31 2 *": February 31st never
// exists). The scan starts at the next whole minute so an entry firing at
// `after`'s minute reports its following occurrence.
func (m Matcher) Next(after time.Time, horizon time.Duration) (time.Time, bool) {
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := after.Add(horizon)
	for !t.After(limit) {
		if m.Matches(t) {
			return t, true
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}, false
}
