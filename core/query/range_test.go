package query

import (
	"testing"
	"time"
)

var testNow = time.Date(2026, 8, 10, 20, 30, 0, 0, time.UTC)

func TestParseTZ(t *testing.T) {
	if loc, err := ParseTZ("utc"); err != nil || loc != time.UTC {
		t.Errorf("utc → %v, %v", loc, err)
	}
	if loc, err := ParseTZ(""); err != nil || loc != time.Local {
		t.Errorf("empty → %v, %v (want Local)", loc, err)
	}
	if loc, err := ParseTZ("local"); err != nil || loc != time.Local {
		t.Errorf("local → %v, %v (want Local)", loc, err)
	}
	if loc, err := ParseTZ("Asia/Tokyo"); err != nil || loc.String() != "Asia/Tokyo" {
		t.Errorf("Asia/Tokyo → %v, %v", loc, err)
	}
	if _, err := ParseTZ("Nowhere/Bogus"); err == nil {
		t.Error("bogus tz should error")
	}
}

func TestParseInstant_Timezone(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("tzdata unavailable:", err)
	}
	// A bare date is midnight in the given zone.
	u, err := ParseInstant("2026-07-05", tokyo, testNow)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 7, 5, 0, 0, 0, 0, tokyo).Unix()
	if u != want {
		t.Errorf("since 2026-07-05 JST = %d, want %d", u, want)
	}
	// UTC midnight of the same date is 9 hours later than JST midnight.
	uu, _ := ParseInstant("2026-07-05", time.UTC, testNow)
	if uu-u != 9*3600 {
		t.Errorf("UTC−JST midnight = %ds, want %d", uu-u, 9*3600)
	}
}

func TestParseInstant_TodayInZone(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("tzdata unavailable:", err)
	}
	u, err := ParseInstant("today", tokyo, testNow)
	if err != nil {
		t.Fatal(err)
	}
	now := testNow.In(tokyo)
	want := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, tokyo).Unix()
	if u != want {
		t.Errorf("today JST = %d, want local midnight %d", u, want)
	}
}

func TestParseInstant_Datetime(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("tzdata unavailable:", err)
	}
	// Local datetime interpreted in the given zone.
	u, err := ParseInstant("2026-07-01T09:00", tokyo, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 7, 1, 9, 0, 0, 0, tokyo).Unix(); u != want {
		t.Errorf("datetime JST = %d, want %d", u, want)
	}
	// With seconds.
	u2, _ := ParseInstant("2026-07-01T09:30:15", tokyo, testNow)
	if want := time.Date(2026, 7, 1, 9, 30, 15, 0, tokyo).Unix(); u2 != want {
		t.Errorf("datetime+sec = %d, want %d", u2, want)
	}
	// RFC3339 carries its own offset (Z = UTC), independent of loc.
	u3, _ := ParseInstant("2026-07-01T00:00:00Z", tokyo, testNow)
	if want := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC).Unix(); u3 != want {
		t.Errorf("rfc3339 = %d, want %d", u3, want)
	}
}

// `--since=-5d` used to land five days in the FUTURE and report nothing, with
// exit status 0. A range that cannot be meant is an error.
func TestParseInstant_RejectsRangesThatCannotBeMeant(t *testing.T) {
	for _, s := range []string{"-5d", "-1d", "99999999999d"} {
		if u, err := ParseInstant(s, time.UTC, testNow); err == nil {
			t.Errorf("ParseInstant(%q) = %d (%s), want an error", s, u, time.Unix(u, 0).UTC())
		}
	}
	for _, s := range []string{"0d", "7d", "3650d"} {
		if _, err := ParseInstant(s, time.UTC, testNow); err != nil {
			t.Errorf("ParseInstant(%q): %v", s, err)
		}
	}
}

// A bare --until date ends at that calendar day's last second in the zone. The
// day is 23 or 25 hours long when daylight saving starts or ends, so adding 24
// hours overshoots into the next day or stops an hour short.
func TestParseEnd_EndOfDayAcrossDST(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("tzdata unavailable:", err)
	}
	for _, day := range []string{"2026-03-08", "2026-11-01", "2026-07-01"} {
		u, err := ParseEnd(day, ny, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := time.Unix(u, 0).In(ny).Format("2006-01-02T15:04:05"), day+"T23:59:59"; got != want {
			t.Errorf("ParseEnd(%q) = %s, want %s", day, got, want)
		}
	}
}

// "today" as an end is a date, so it includes today: read as its midnight, it
// left out the very day it names, and since today until today was one second.
func TestParseEnd_TodayIncludesToday(t *testing.T) {
	for _, loc := range []*time.Location{time.UTC, time.FixedZone("ahead", 9*3600)} {
		today, err := ParseEnd("today", loc, testNow)
		if err != nil {
			t.Fatal(err)
		}
		date, err := ParseEnd(testNow.In(loc).Format("2006-01-02"), loc, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if today != date || today < testNow.Unix() {
			t.Errorf("%s: until today = %d, until that date = %d", loc, today, date)
		}
	}
}

// A query includes both ends, so the two periods must not share the boundary
// second, and must be equally long.
func TestRangePrevious(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, tc := range []struct{ in, want Range }{
		{Range{Since: 500, Until: 599}, Range{Since: 400, Until: 499}},
		{Range{Since: 901}, Range{Since: 801, Until: 900}}, // open end → now
		{Range{Since: 10, Until: 500}, Range{Since: 1, Until: 9}},
	} {
		if got := tc.in.Previous(now); got != tc.want {
			t.Errorf("%+v.Previous = %+v, want %+v", tc.in, got, tc.want)
		}
	}
}

// "month" starts on the 1st and, as an end, runs to the month's last second —
// in December too.
func TestParse_Month(t *testing.T) {
	now := time.Date(2026, 12, 15, 20, 30, 0, 0, time.UTC)
	r, err := ParseRange("month", "month", time.UTC, now)
	if err != nil {
		t.Fatal(err)
	}
	want := Range{Since: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Unix(), Until: time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC).Unix()}
	if r != want {
		t.Errorf("month = %+v, want %+v", r, want)
	}
}

func TestParseInstant_Forms(t *testing.T) {
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, tokyo)
	cases := map[string]time.Time{
		"":                     {},
		"today":                time.Date(2026, 9, 15, 0, 0, 0, 0, tokyo),
		"month":                time.Date(2026, 9, 1, 0, 0, 0, 0, tokyo),
		"7d":                   now.AddDate(0, 0, -7),
		"2026-09-10":           time.Date(2026, 9, 10, 0, 0, 0, 0, tokyo),
		"2026-09-10T09:30":     time.Date(2026, 9, 10, 9, 30, 0, 0, tokyo),
		"2026-09-10T00:00:00Z": time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC),
	}
	for in, want := range cases {
		got, err := ParseInstant(in, tokyo, now)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if want.IsZero() && got != 0 {
			t.Fatalf("%q: want 0 got %d", in, got)
		}
		if !want.IsZero() && got != want.Unix() {
			t.Fatalf("%q: got %v want %v", in, time.Unix(got, 0).In(tokyo), want)
		}
	}
	if _, err := ParseInstant("yesterday", tokyo, now); err == nil {
		t.Fatal("bad form must error")
	}
	// A bare --until date is inclusive.
	u, _ := ParseEnd("2026-09-10", tokyo, now)
	if u != time.Date(2026, 9, 10, 23, 59, 59, 0, tokyo).Unix() {
		t.Fatalf("until: %v", time.Unix(u, 0).In(tokyo))
	}
}

// A date, today and the end of either are that date's own hours, also where the
// clocks skip its midnight.
func TestDatesWithoutAMidnight(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago") // 2026-09-06 begins at 01:00
	if err != nil {
		t.Skip("no tzdata")
	}
	now := time.Date(2026, 9, 6, 15, 0, 0, 0, loc)
	first := time.Date(2026, 9, 6, 1, 0, 0, 0, loc).Unix()
	last := time.Date(2026, 9, 6, 23, 59, 59, 0, loc).Unix()
	for _, s := range []string{"2026-09-06", "today"} {
		if got, err := ParseInstant(s, loc, now); err != nil || got != first {
			t.Errorf("since %s = %s, %v", s, time.Unix(got, 0).In(loc), err)
		}
		if got, err := ParseEnd(s, loc, now); err != nil || got != last {
			t.Errorf("until %s = %s, %v", s, time.Unix(got, 0).In(loc), err)
		}
	}
	if got, err := ParseEnd("2026-09-05", loc, now); err != nil || got != first-1 {
		t.Errorf("until the day before = %s, %v", time.Unix(got, 0).In(loc), err)
	}
}
