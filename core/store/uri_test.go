package store

import "testing"

// A URI needs an empty authority and a rooted path; a Windows path has neither
// a leading slash nor forward ones, and "file://C:%5C…" names a host.
func TestSlashedURI(t *testing.T) {
	for _, tc := range []struct{ slashed, want string }{
		{"/Users/a/usage.db", "file:///Users/a/usage.db"},
		{"/x/what?/a#b/100%/usage.db", "file:///x/what%3F/a%23b/100%25/usage.db"},
		{"C:/Users/a b/usage.db", "file:///C:/Users/a%20b/usage.db"},
		{"//server/share/usage.db", "file:////server/share/usage.db"},
	} {
		if got := slashedURI(tc.slashed); got != tc.want {
			t.Errorf("slashedURI(%q) = %q, want %q", tc.slashed, got, tc.want)
		}
	}
}
