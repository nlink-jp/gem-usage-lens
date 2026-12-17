package query

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nlink-jp/gem-usage-lens/core/calendar"
)

// Range is a span of time in unix seconds. Both ends are included; 0 means
// unbounded, as in store.Filter.
type Range struct {
	Since int64
	Until int64
}

// Previous is the equally long range that ends where r begins. Both ends of a
// range are included, so it stops one second before r starts; sharing that
// second would count its records in both. An open end is taken at now. It never
// reaches 0, which would read as "unbounded".
func (r Range) Previous(now time.Time) Range {
	until := r.Until
	if until == 0 {
		until = now.Unix()
	}
	return Range{
		Since: max(r.Since-(until-r.Since)-1, 1),
		Until: max(r.Since-1, 1),
	}
}

// ParseTZ maps a timezone value to a location: "" / "local" → the machine's
// local time, "utc" → UTC, otherwise an IANA name (e.g. "Asia/Tokyo"). Day
// boundaries and "today" are computed in this zone; stored timestamps stay
// absolute (UTC).
func ParseTZ(s string) (*time.Location, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "local":
		return time.Local, nil
	case "utc":
		return time.UTC, nil
	default:
		loc, err := time.LoadLocation(strings.TrimSpace(s))
		if err != nil {
			return nil, fmt.Errorf("bad timezone %q (want local | utc | an IANA name like Asia/Tokyo)", s)
		}
		return loc, nil
	}
}

// maxRelativeDays bounds "Nd" at a century: far past any record, and small
// enough that the calendar arithmetic cannot overflow.
const maxRelativeDays = 36500

// dateLayout is a bare date. It is read without a zone: where the clocks skip
// its midnight, reading it in one gives an instant of the day before.
const dateLayout = "2006-01-02"

// ParseInstant interprets an absolute date (YYYY-MM-DD, its midnight), a
// datetime, RFC 3339, a relative "Nd" counted back from now, "today", or
// "month" (the 1st of this month, 00:00), in loc. Empty means unbounded (0).
func ParseInstant(s string, loc *time.Location, now time.Time) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	now = now.In(loc)
	switch {
	case s == "today":
		y, m, d := now.Date()
		return calendar.DayStart(y, m, d, loc).Unix(), nil
	case s == "month":
		return calendar.DayStart(now.Year(), now.Month(), 1, loc).Unix(), nil
	case strings.HasSuffix(s, "d"):
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil {
			return 0, fmt.Errorf("bad relative range %q (want e.g. 7d)", s)
		}
		// "-5d" would count forward, into days that have no records yet.
		if n < 0 || n > maxRelativeDays {
			return 0, fmt.Errorf("bad relative range %q (want 0d to %dd, counted back from now)", s, maxRelativeDays)
		}
		return now.AddDate(0, 0, -n).Unix(), nil
	default:
		// An exact instant: RFC3339 (with its own offset), or a local datetime
		// (interpreted in loc).
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.Unix(), nil
		}
		for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04"} {
			if t, err := time.ParseInLocation(layout, s, loc); err == nil {
				return t.Unix(), nil
			}
		}
		d, err := time.Parse(dateLayout, s)
		if err != nil {
			return 0, fmt.Errorf("bad date %q (want YYYY-MM-DD[THH:MM[:SS]] | RFC3339 | Nd | today | month)", s)
		}
		return calendar.DayStart(d.Year(), d.Month(), d.Day(), loc).Unix(), nil
	}
}

// ParseEnd is ParseInstant for the end of a range: a bare date, "today" and
// "month" run to their last second in loc; a datetime is exact.
func ParseEnd(s string, loc *time.Location, now time.Time) (int64, error) {
	s = strings.TrimSpace(s)
	switch n := now.In(loc); s {
	case "today":
		s = n.Format(dateLayout)
	case "month":
		return calendar.DayStart(n.Year(), n.Month()+1, 1, loc).Add(-time.Second).Unix(), nil
	}
	if d, err := time.Parse(dateLayout, s); err == nil {
		// By the calendar, not by 24 hours: a day that starts or ends daylight
		// saving is 23 or 25 hours long.
		return calendar.DayStart(d.Year(), d.Month(), d.Day()+1, loc).Add(-time.Second).Unix(), nil
	}
	return ParseInstant(s, loc, now)
}

// ParseRange reads both ends of a range.
func ParseRange(since, until string, loc *time.Location, now time.Time) (Range, error) {
	from, err := ParseInstant(since, loc, now)
	if err != nil {
		return Range{}, fmt.Errorf("since: %w", err)
	}
	to, err := ParseEnd(until, loc, now)
	if err != nil {
		return Range{}, fmt.Errorf("until: %w", err)
	}
	return Range{Since: from, Until: to}, nil
}
