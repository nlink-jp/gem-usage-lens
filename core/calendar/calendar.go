// Package calendar says when a date begins.
package calendar

import "time"

// DayStart returns the first instant of the date y-m-d in loc. m and d may lie
// outside their ranges, as for time.Date.
//
// Mostly that is midnight. Where the clocks go forward at midnight (Chile,
// Cuba, Egypt) that date has none, and time.Date answers with one an hour off,
// on whichever side of the change its arithmetic lands. The date then begins at
// the change. A date left out altogether (Samoa, 30 December 2011) begins and
// ends there. Where the clocks go back over midnight, the first one counts.
func DayStart(y int, m time.Month, d int, loc *time.Location) time.Time {
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	asked := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	ty, tm, td := t.Date()
	got := time.Date(ty, tm, td, t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
	before, after := t.ZoneBounds()
	switch {
	case got.Before(asked):
		return after
	case got.After(asked):
		return before
	case !before.IsZero():
		_, now := t.Zone()
		_, earlier := before.Add(-time.Second).Zone()
		if first := t.Add(time.Duration(now-earlier) * time.Second); earlier > now && first.Before(before) {
			return first
		}
	}
	return t
}
