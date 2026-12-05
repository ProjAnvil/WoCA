package scheduled

import (
	"testing"
	"time"
)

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

func TestParseCronRejects(t *testing.T) {
	for _, spec := range []string{"", "* * * *", "60 * * * *", "* 24 * * *", "x * * * *"} {
		if _, err := ParseCron(spec); err == nil {
			t.Errorf("ParseCron(%q) should fail", spec)
		}
	}
}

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

func TestNextImpossibleSpec(t *testing.T) {
	m, err := ParseCron("0 0 31 2 *") // February 31st never exists
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Next(time.Now(), NextHorizon); ok {
		t.Fatal("February 31st must report no next occurrence")
	}
}
