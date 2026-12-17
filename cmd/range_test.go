package cmd

import (
	"testing"
	"time"
)

// `--since=-5d` used to land five days in the FUTURE and report nothing, with
// exit status 0. A range that cannot be meant is an error.
func TestParseSince_RejectsRangesThatCannotBeMeant(t *testing.T) {
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	for _, s := range []string{"-5d", "-1d", "99999999999d"} {
		if u, err := parseSince(s, time.UTC, now); err == nil {
			t.Errorf("parseSince(%q) = %d (%s), want an error", s, u, time.Unix(u, 0).UTC())
		}
	}
	for _, s := range []string{"0d", "7d", "3650d"} {
		if _, err := parseSince(s, time.UTC, now); err != nil {
			t.Errorf("parseSince(%q): %v", s, err)
		}
	}
}
