// Package calendar says when a date begins.
package calendar

import "time"

// DayStart returns the first instant of the date y-m-d in loc. m and d may lie
// outside their ranges, as for time.Date.
//
// Mostly that is midnight. Where the clocks go forward at midnight (Chile,
// Cuba, Egypt) that date has none, and time.Date answers with one an hour off,
// on whichever side of the change its arithmetic lands: 23:00 of the day before,
// or 01:00. The date then begins at the change.
func DayStart(y int, m time.Month, d int, loc *time.Location) time.Time {
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if t.Hour() == 0 && t.Minute() == 0 {
		return t
	}
	before, after := t.ZoneBounds()
	if t.Hour() >= 12 { // still the day before
		return after
	}
	return before
}
