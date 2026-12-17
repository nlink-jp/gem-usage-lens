// Package ingest orchestrates bringing the durable store up to date from the
// transcripts: discover → parse (incrementally) → price → upsert.
package ingest

import (
	"errors"
	"os"

	"github.com/nlink-jp/gem-usage-lens/core/collect"
	"github.com/nlink-jp/gem-usage-lens/core/cost"
	"github.com/nlink-jp/gem-usage-lens/core/model"
	"github.com/nlink-jp/gem-usage-lens/core/pricing"
	"github.com/nlink-jp/gem-usage-lens/core/store"
)

// Result summarizes an ingest run.
type Result struct {
	FilesScanned int
	FilesChanged int
	NewRecords   int
	FileErrors   int

	// ScannedByRoot counts the files scanned under each root, by its name.
	ScannedByRoot map[string]int
	// SkippedFiles counts files under gem-agent's root whose names would take
	// nagent's key form; they are not read (ADR-0002 decision 2).
	SkippedFiles int
	// RootErrors keeps, by root name, a root whose listing failed. The other
	// root is still ingested (design §2.5).
	RootErrors map[string]string

	// Legacy counts records recovered from pre-ADR-0057 transcripts on this
	// run (their files under-count); Skipped counts legacy side-call records
	// that had no model to price with; ChecksumMismatches counts records whose
	// buckets did not add up to the API's total.
	Legacy             int
	Skipped            int
	ChecksumMismatches int
	// ToolPromptDerived counts records whose tool-use prompt tokens were
	// filled from the checksum remainder (gem-agent does not write the bucket).
	ToolPromptDerived int
	// ProjectsFilled counts stored rows that had no project and were given
	// the one their transcript's `.project` marker names.
	ProjectsFilled int64

	// UnknownModels counts the records just ingested whose model is absent
	// from the rate table, keyed by model id. Such records are stored at $0,
	// so surfacing them is what turns a silent under-count into a visible
	// warning. Add the model (config or table) and run Reprice to fix history.
	// Only priced kinds count: a local model has no Vertex price to miss.
	UnknownModels map[string]int
}

// RepriceResult reports a Reprice pass: the store-level totals plus any
// models still missing from the rate table (those rows stay at $0).
type RepriceResult struct {
	store.RepriceResult
	UnknownModels map[string]int
}

// missingPrice reports whether a record carries tokens a Vertex price should
// have covered but the table does not know its model.
func missingPrice(rec model.UsageRecord, tbl pricing.Table) bool {
	return model.Priced(rec.BackendKind) && model.Billable(rec.Model) && !tbl.Known(rec.Model)
}

// Reprice recomputes the cost of every stored record against tbl, without
// re-reading any transcript. Ingest is incremental — already-consumed bytes
// are never revisited and Upsert is DO NOTHING — so a rate-table change
// otherwise applies only to future records. This applies it to the past too.
// A record's stored kind and region are the ones priced: a non-Vertex row
// stays at 0.
func Reprice(st store.Store, tbl pricing.Table, dryRun bool) (RepriceResult, error) {
	unknown := map[string]int{}
	sr, err := st.Reprice(func(rec model.UsageRecord) model.Cost {
		if missingPrice(rec, tbl) {
			unknown[rec.Model]++
		}
		return cost.ComputeRecord(rec, tbl)
	}, dryRun)
	return RepriceResult{RepriceResult: sr, UnknownModels: unknown}, err
}

// discover lists a root's transcripts; a var so a test can make a listing fail.
var discover = collect.Discover

// Run brings the store up to date from every root. host stamps provenance on
// every record. Incremental: only appended bytes are read; upserts are
// idempotent; a file error skips that file and continues, and a root whose
// listing fails is recorded in RootErrors while the others are ingested. A run
// that read every root is recorded in the store, also when nothing was new.
func Run(st store.Store, roots []collect.Root, tbl pricing.Table, host string) (Result, error) {
	before, err := st.Freshness()
	if err != nil {
		return Result{}, err
	}
	res, err := runRoots(st, roots, tbl, host)
	if err == nil && len(res.RootErrors) == 0 {
		return res, st.RecordIngestRun(res.FileErrors)
	}
	return res, errors.Join(err, st.RecordPartialIngest(before))
}

func runRoots(st store.Store, roots []collect.Root, tbl pricing.Table, host string) (Result, error) {
	res := Result{ScannedByRoot: map[string]int{}}
	for _, root := range roots {
		files, err := discover(root.Path)
		if err != nil {
			if res.RootErrors == nil {
				res.RootErrors = map[string]string{}
			}
			res.RootErrors[root.Name] = err.Error()
			continue
		}
		for _, path := range files {
			if root.Skips(path) {
				res.SkippedFiles++
				continue
			}
			res.FilesScanned++
			res.ScannedByRoot[root.Name]++
			if err := ingestFile(st, root, path, tbl, host, &res); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

// ingestFile reads one file's appended bytes into the store. Its error is a
// store error, which stops the run; a file that cannot be read is counted.
func ingestFile(st store.Store, root collect.Root, path string, tbl pricing.Table, host string, res *Result) error {
	offset, _, ps, err := st.IngestState(path)
	if err != nil {
		return err
	}
	ref := root.Ref(path)
	recs, stats, newOffset, newState, err := collect.ParseFrom(path, ref, offset, ps, host)
	if err != nil {
		res.FileErrors++
		return nil
	}
	if stats.ProjectFromMarker != "" {
		// Rows an earlier build stored from this header-less file have no
		// project; name them, whether or not anything was appended
		// (docs/en/intake-usage-design.md §3.2).
		n, err := st.FillProject(ref.KeyBase, stats.ProjectFromMarker)
		if err != nil {
			return err
		}
		res.ProjectsFilled += n
	}
	var mtime int64
	if fi, err := os.Stat(path); err == nil {
		mtime = fi.ModTime().Unix()
	}
	if newOffset == offset && len(recs) == 0 {
		// Nothing appended. A state learned by this pass — a first read by
		// this build of a file an earlier build had read — is still stored,
		// or the next pass would scan for it again (design §2.5).
		if newState != ps {
			return st.SetIngestState(path, newOffset, mtime, newOffset, newState)
		}
		return nil
	}
	res.FilesChanged++
	res.Legacy += stats.Legacy + stats.LegacySide
	res.Skipped += stats.Skipped
	res.ChecksumMismatches += stats.ChecksumMismatch
	res.ToolPromptDerived += stats.ToolPromptDerived

	priced := make([]model.PricedRecord, len(recs))
	for i, r := range recs {
		if missingPrice(r, tbl) {
			if res.UnknownModels == nil {
				res.UnknownModels = map[string]int{}
			}
			res.UnknownModels[r.Model]++
		}
		priced[i] = model.PricedRecord{UsageRecord: r, Cost: cost.ComputeRecord(r, tbl)}
	}
	n, err := st.Upsert(priced)
	if err != nil {
		return err
	}
	res.NewRecords += n
	return st.SetIngestState(path, newOffset, mtime, newOffset, newState)
}
