package cronexpr

import (
	"testing"
	"time"
)

// Given a "30 9 * * 1-5" spec, When Matches evaluates a Monday and a
// Sunday at 9:30, Then the weekday matches and the weekend does not.
func TestParseCronAcceptsAndMatches(t *testing.T) {
	m, err := ParseCron("30 9 * * 1-5")
	if err != nil {
		t.Fatalf("ParseCron: %v", err)
	}
	mon := time.Date(2026, 12, 7, 9, 30, 0, 0, time.Local) // a Monday
	if !m.Matches(mon) {
		t.Fatal("9:30 on a weekday must match 30 9 * * 1-5")
	}
	sun := time.Date(2026, 12, 6, 9, 30, 0, 0, time.Local) // a Sunday
	if m.Matches(sun) {
		t.Fatal("Sunday must not match 30 9 * * 1-5")
	}
}

// Given empty, short-field, out-of-range, and non-numeric specs, When
// ParseCron parses each, Then every one errors.
func TestParseCronRejects(t *testing.T) {
	for _, spec := range []string{"", "* * * *", "60 * * * *", "* 24 * * *", "x * * * *"} {
		if _, err := ParseCron(spec); err == nil {
			t.Errorf("ParseCron(%q) should fail", spec)
		}
	}
}

// Given an every-minute spec and a mid-minute timestamp, When Next
// computes the next fire, Then it lands at the start of the following
// minute, not the current one.
func TestNextSkipsCurrentMinute(t *testing.T) {
	m, err := ParseCron("* * * * *")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2026, 12, 6, 10, 0, 30, 0, time.Local)
	got, ok := m.Next(after, NextHorizon)
	if !ok || !got.Equal(after.Truncate(time.Minute).Add(time.Minute)) {
		t.Fatalf("Next = %v ok=%v, want the minute after %v", got, ok, after)
	}
}

// Given a spec for February 31st, When Next searches the horizon,
// Then it reports no next occurrence.
func TestNextImpossibleSpec(t *testing.T) {
	m, err := ParseCron("0 0 31 2 *") // February 31st never exists
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Next(time.Now(), NextHorizon); ok {
		t.Fatal("February 31st must report no next occurrence")
	}
}

// Given specs with steps, lists, ranges, and stepped wildcards plus
// zero steps, inverted ranges, and empty list parts, When ParseCron
// parses each, Then the valid shapes pass and the invalid ones error.
func TestParseCronFieldShapes(t *testing.T) {
	for _, spec := range []string{
		"*/15 0,6,12,18 1-7 * 1-5", // steps, lists, ranges
		"5-50/10 * * * *",          // stepped range
		"* * */2 * *",              // stepped wildcard day
	} {
		if _, err := ParseCron(spec); err != nil {
			t.Errorf("ParseCron(%q): %v", spec, err)
		}
	}
	for _, spec := range []string{
		"*/0 * * * *",  // zero step
		"1-0 * * * *",  // inverted range
		"0 0 */0 * *",  // zero step in day field
		"0-59,, * * *", // empty list part
	} {
		if _, err := ParseCron(spec); err == nil {
			t.Errorf("ParseCron(%q) should fail", spec)
		}
	}
}

// Given a spec restricting both day-of-month and day-of-week ("0 0 13
// * 5"), When Matches evaluates days, Then either field matching is
// enough (Vixie cron semantics) and a day matching neither fails.
func TestVixieBothDayFields(t *testing.T) {
	// When day-of-month AND day-of-week are both restricted, either one
	// matching is enough.
	m, err := ParseCron("0 0 13 * 5") // the 13th, or any Friday
	if err != nil {
		t.Fatal(err)
	}
	fridayThe11th := time.Date(2026, 12, 11, 0, 0, 0, 0, time.Local) // a Friday
	the13th := time.Date(2026, 12, 13, 0, 0, 0, 0, time.Local)       // a Sunday, the 13th
	if !m.Matches(fridayThe11th) || !m.Matches(the13th) {
		t.Fatal("both-day-fields spec must match on either field")
	}
	saturdayThe12th := time.Date(2026, 12, 12, 0, 0, 0, 0, time.Local) // neither
	if m.Matches(saturdayThe12th) {
		t.Fatal("neither-field day must not match")
	}
}
