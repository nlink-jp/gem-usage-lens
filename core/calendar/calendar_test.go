package calendar

import (
	"testing"
	"time"
)

// Every date has one first instant: it carries that date, and the second before
// it carries the one before.
func TestDayStart(t *testing.T) {
	for _, name := range []string{"America/Santiago", "America/Havana", "Africa/Cairo", "Asia/Beirut",
		"America/New_York", "Europe/Berlin", "Australia/Lord_Howe", "Asia/Tokyo"} {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Skip("no tzdata")
		}
		for i := range 3 * 366 {
			want := time.Date(2025, 1, 1+i, 0, 0, 0, 0, time.UTC)
			got := DayStart(want.Year(), want.Month(), want.Day(), loc)
			if d := got.Format("2006-01-02"); d != want.Format("2006-01-02") {
				t.Fatalf("%s: %s begins %s", name, want.Format("2006-01-02"), got)
			}
			if d := got.Add(-time.Second).Format("2006-01-02"); d != want.AddDate(0, 0, -1).Format("2006-01-02") {
				t.Fatalf("%s: the second before %s is on %s", name, got, d)
			}
			if over := DayStart(2025, 1, 1+i, loc); !over.Equal(got) {
				t.Fatalf("%s: January %d, 2025 begins %s, want %s", name, 1+i, over, got)
			}
		}
	}
}

// Past changes of the zones' own making: a date that never was, and a midnight
// that came twice.
func TestDayStart_OddDates(t *testing.T) {
	apia, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Skip("no tzdata")
	}
	d31 := DayStart(2011, 12, 31, apia)
	if got := DayStart(2011, 12, 30, apia); !got.Equal(d31) || got.Format("2006-01-02") != "2011-12-31" {
		t.Errorf("the date left out begins %s, want where the 31st does, %s", got, d31)
	}
	amman, err := time.LoadLocation("Asia/Amman") // 2021-10-29 01:00 became 00:00
	if err != nil {
		t.Skip("no tzdata")
	}
	got := DayStart(2021, 10, 29, amman)
	if got.Hour() != 0 || got.Add(-time.Second).Day() != 28 {
		t.Errorf("a midnight that came twice: %s, and before it %s", got, got.Add(-time.Second))
	}
}
