// Package mcpserver answers questions about the stored usage as Model Context
// Protocol tools over stdio (ADR-0003). The protocol is nlink-jp/mcp's and the
// tool conventions are nlink-jp/mcptool's (organization ADR-030, ADR-031); the
// numbers are core/query's, the ones the CLI prints. This package holds what
// is left: reading the arguments, the shape of the answers, the error codes.
//
// It only reads. The store is opened read-only for each call and closed after
// it, no transcript is opened, and nothing is sent anywhere. The config file is
// read by get_budget alone, as by the CLI's `budget`.
package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/gem-usage-lens/core/store"
)

// maxResponse bounds an answer in bytes. The row limit does not: a project
// path has no length limit of its own.
const maxResponse = 256 << 10

// staleAfter is how old the last ingest may be before an answer says so: twice
// the interval `daemon install` uses by default.
const staleAfter = 30 * time.Minute

// costBasis travels with every amount, so that none is taken for a bill.
const costBasis = "list_price_equivalent"

type service struct {
	path string
	now  func() time.Time
}

// New returns the server reading the store at path, its tools registered.
// Serve it with mcptool/serve's Run. The store need not exist yet.
func New(path, version string) (*mcptool.Server, error) {
	return newServer(&service{path: path, now: time.Now}, version)
}

func newServer(s *service, version string) (*mcptool.Server, error) {
	ms, err := mcptool.New(mcptool.Info{Name: "gem-usage-lens", Version: version, Instructions: instructions}, mcptool.Options{})
	if err != nil {
		return nil, err
	}
	for _, add := range []func(*mcptool.Server) error{s.addUsage, s.addSummary, s.addReport, s.addBudget} {
		if err := add(ms); err != nil {
			return nil, err
		}
	}
	return ms, nil
}

// view reads the store once for an answer, with how fresh it is. fn may run
// more than once (store.View), so it assigns and never accumulates.
func (s *service) view(ctx context.Context, now time.Time, loc *time.Location, fn func(store.Reader) error) (data, error) {
	var f store.Freshness
	err := store.View(ctx, s.path, func(r store.Reader) error {
		if err := fn(r); err != nil {
			return err
		}
		var err error
		f, err = r.Freshness()
		return err
	})
	if err != nil {
		return data{}, storeError(err)
	}
	return describe(f, now, loc), nil
}

// data is how recent the stored data is. Every answer with numbers carries it:
// the server does not ingest, so "no usage" and "not ingested" would otherwise
// read the same.
type data struct {
	LastIngestAt   *string `json:"last_ingest_at"`
	NewestRecordAt *string `json:"newest_record_at"`
	Note           string  `json:"note,omitempty"`
}

func describe(f store.Freshness, now time.Time, loc *time.Location) data {
	const how = "The user starts gem-usage-lens-gui, or runs `gem-usage-lens ingest`."
	d := data{LastIngestAt: stamp(f.LastIngest, loc), NewestRecordAt: stamp(f.NewestRecord, loc)}
	age := now.Sub(f.LastIngest)
	switch {
	case f.LastIngest.IsZero():
		d.Note = "The store shows no ingest that read everything, so recent usage may be missing. " + how
	case age > staleAfter:
		d.Note = fmt.Sprintf("The last ingest the store shows was %s ago, so later usage may be missing. %s", roughly(age), how)
	case f.FileErrors > 0:
		d.Note = fmt.Sprintf("The last ingest skipped %d file(s) it could not read, so some usage may be missing.", f.FileErrors)
	}
	return d
}

// roughly renders an age in its largest unit.
func roughly(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%d days", int(d/(24*time.Hour)))
	case d >= 2*time.Hour:
		return fmt.Sprintf("%d hours", int(d/time.Hour))
	default:
		return fmt.Sprintf("%d minutes", int(d/time.Minute))
	}
}

// stamp renders an instant as RFC 3339 in loc, nil when it is not known.
func stamp(t time.Time, loc *time.Location) *string {
	if t.IsZero() {
		return nil
	}
	s := t.In(loc).Format(time.RFC3339)
	return &s
}

// usd rounds an amount to a millionth, where the noise of summing floats ends.
func usd(v float64) float64 { return math.Round(v*1e6) / 1e6 }

// answer encodes v, refusing an answer over maxResponse rather than cutting it.
func answer(v any, tooLarge string) (any, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	if b.Len() > maxResponse {
		return nil, mcptool.Errorf(CodeTooLarge, "the answer is %d bytes, over the limit of %d. %s", b.Len(), maxResponse, tooLarge)
	}
	return mcptool.Text(string(bytes.TrimRight(b.Bytes(), "\n"))), nil
}
