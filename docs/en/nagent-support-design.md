# Reading nagent's transcripts — detailed design and development plan

| Field | Value |
|---|---|
| Status | Approved (2026-11-30) |
| Date | 2026-11-30 |
| Conceptual design | [ADR-0002](adr/0002-read-nagent-transcripts.md) (decisions and alternatives; this document does not change them) |
| Revision | 2026-11-30: four gaps found by the independent implementation pass, filled by the author's decision (§5) |
| Scope | The gem-usage-lens CLI. The GUI is a separate repository; only its JSON contract is set here (ADR-0002 decision 7) |

Under ADR-029 §5 a change to a published tool is designed in an ADR. This
document turns ADR-0002 into a detailed design and a development plan; where it
decides something the ADR does not, it says "not in the ADR" and gives the reason.

## 1. Components and flow

```
platform / config ─→ cmd: decide the two roots (Root), check they do not overlap
                          │
                          ▼
collect.Discover(root) ─→ collect.ParseFrom(path, root, state)
   reads the header, uses and resumed; resolves each record's kind and region (resolve)
                          │  model.UsageRecord (with Runtime, Backend, BackendKind, LocationAssumed)
                          ▼
cost.ComputeRecord ─→ store.Upsert / ingest_state (remembers first_resumed)
                          │
                          ▼
store.Query ─→ aggregate.Partition(scope) ─→ Aggregate / Summarize / budget.Consume ─→ cmd tables and JSON
```

Where each ADR-0002 decision lands:

| ADR-0002 | Component |
|---|---|
| Decision 1 (two roots, overlap, verify at zero) | §2.1 platform and config, §2.7 cmd |
| Decision 2 (keys, files starting with `nagent:`) | §2.2 collect |
| Decision 3 (columns, existing rows, detecting mis-ingested records) | §2.4 store, §2.7 doctor |
| Decision 4 (resolving the kind, pricing) | §2.3 resolve, §2.5 cost and ingest |
| Decision 5 (scope, aggregated rows, `excluded`, breakdowns) | §2.6 aggregate, §2.7 cmd |
| Decision 6 (region, LOC-ASSUMED) | §2.3 resolve, §2.2 collect (resumed), §2.7 verify |
| Decision 7 (JSON contract) | §2.6 aggregate |
| Decision 8 (descriptions) | §4 development plan, step 2-7 |
| Decision 9 (librarian) | §2.3 model |

## 2. Detailed design per component

### 2.1 platform and config: the roots

- **Inputs**: the environment variables `GEMAGENT_STATE_DIR` and
  `NAGENT_STATE_DIR`; config `[sources]` `sessions_root` and
  `nagent_sessions_root`; the flags `--sessions-root` and `--nagent-sessions-root`.
- **Output**: two `collect.Root` values. Each has `Name` (`gem-agent` | `nagent`),
  `Path`, `KeyPrefix` (`""` for gem-agent, `"nagent:"` for nagent) and `Origin`
  (`default` | `env` | `config` | `flag`).
- **Procedure**:
  - `platform.SessionsRoot()` becomes `platform.DefaultRoots()`, which returns both
    defaults and whether each came from the environment. The constants are
    `GemAgentStateDirEnv` and `NagentStateDirEnv`.
  - Precedence is as today: flag > config > default. `cmd.resolveRoots(def, cfg,
    flags)` is a pure function and sets each `Root`'s `Origin`.
  - `config.Sources` gains `NagentSessionsRoot string
    \`toml:"nagent_sessions_root"\``, with `config.NagentSessionsRoot(def)`.
- **Overlap check**: `collect.CheckOverlap(a, b Root) error`.
  - Each path is made absolute with `filepath.Abs` and resolved with
    `filepath.EvalSymlinks`. A path that cannot be resolved because it does not
    exist is compared as the cleaned absolute path.
  - When the two are equal, or one starts with the other plus a separator, it
    returns an error naming both roots and paths.
  - When the strings do not match, it still walks the ancestors of the longer path
    and treats an `os.SameFile` match with the shorter one as an overlap: macOS's
    default file system ignores case, so comparing strings alone would miss it.
  - `ingest`, `watch`, `verify` and `doctor` call it first. `doctor` shows the
    error as `[OVERLAP]` and exits non-zero.
  - **Not in the ADR**: the ADR names only `ingest` and `doctor`, but `watch`
    ingests and `verify` reads both roots, so the same double count can happen
    there; they check too.
- **Bounds**: `Discover`'s cap of one million entries applies per root, as today.

### 2.2 collect: parsing

- **Header**: `rawHeader` gains `Uses []rawUse`. `rawUse` carries `purpose`,
  `backend`, `backend_kind`, `model` and `location`. nagent does not write
  `location` today; the slot is there so it can be read whatever shape
  nlink-jp/nagent#1 takes (empty when absent). `Header` gains `Uses` and
  `MainBackend()` (the backend of purpose=main, or `""`).
- **Usage record**: `rawUsage` gains `purpose`, `backend`, `backend_kind` and
  `location`.
- **Where the resume is**: the byte offset at which the file's first
  `kind=resumed` line starts, as `FirstResumed` (−1 when there is none).
  - **Not in the ADR**: ingest reads only appended bytes, so a `resumed` read in an
    earlier pass is not seen in the next one. `ParseFrom` therefore takes and
    returns `ParseState{FirstResumed int64; Known bool}`, which is stored in
    `ingest_state` (§2.4). `Known` false means "not known yet"; `Known` true with
    `FirstResumed` −1 means "there is none".
  - How the offset is decided:
    - When reading starts at 0 — including after `ParseFrom` resets `offset` to 0
      (today's handling of a file that shrank; `core/collect/parse.go:141-143`) —
      the value passed in is discarded and it starts at `{−1, true}`.
    - When reading starts above 0 and `Known` is false (a file first read by an
      earlier build), it scans `[0, offset)` once to find it.
    - Only files under the nagent root are scanned. gem-agent records carry no
      `backend` and never match step 2 of §2.3, so they need no offset; gem-agent
      files are treated as `{−1, true}`.
  - The scan's result is stored even when the file has nothing appended (§2.5).
    Otherwise a file with nothing appended would be rescanned on every ingest.
- **Key**: `Root.KeyPrefix + RelKey(root, path) + "@" + line start offset`.
- **Files skipped**: under the gem-agent root, a file whose `RelKey` starts with
  `nagent:` is not read. It is counted in `ingest.Result.SkippedFiles` and in
  `verify`'s row (NOTE `skipped: key prefix`).
- **What each record carries**: `Runtime` (`Root.Name`), `Backend`, and the
  `BackendKind`, `Location` and `LocationAssumed` resolved in §2.3.
- **Failures**: as today, a malformed line is skipped and a file that cannot be
  read is skipped on its own.

### 2.3 model and resolve: kind and region

Pure functions in `core/model`. Their inputs are the record, the header,
`Root.Name`, the record's offset and `FirstResumed`; they touch no file or DB.

- **`ResolveKind`** (the order of ADR-0002 decision 4):
  1. the record's `backend_kind` when non-empty;
  2. the `backend_kind` of the header's `uses` entry for the record's `purpose`;
  3. `vertex` when `Runtime == gem-agent`;
  4. otherwise `unknown`.
- **`Priced(kind) bool`**: true for `vertex`, `unknown` and `""` (existing rows).
  Whether a record is priced, whether it is warned about as unpriced, and whether
  it is in the default scope are all decided by this one function.
- **`ResolveLocation`** (the order of decision 6) returns `(location string,
  assumed bool)`. When `Priced(kind)` is false it returns `("", false)`: a
  non-Vertex call has no region.
  1. the record's `location` when non-empty;
  2. the header's `location`, when the record's `backend` is non-empty, equals
     `hdr.MainBackend()`, and `FirstResumed < 0 || offset < FirstResumed`; as in
     the ADR, an empty header `location` is still decided here — priced as global
     and not counted as assumed. nagent's Vertex profiles always have a location,
     so this does not happen;
  3. the header's `location` when `Runtime == gem-agent` (empty is priced as global,
     as today; that is the existing rule, so it is not counted as assumed);
  4. otherwise `("", true)`. Empty is priced as global (`IsGlobal("")` is true).
- **Call-source constant**: add `SourceLibrarian Source = "librarian"`.
- **`UsageRecord`** gains `Runtime`, `Backend`, `BackendKind` and `LocationAssumed`.

### 2.4 store: columns and migration

- **Columns added to `usage_records`** (`addedColumns`): `runtime TEXT`,
  `backend TEXT`, `backend_kind TEXT`, `location_assumed INTEGER`.
- **Column added to `ingest_state`**: `first_resumed INTEGER`. Today's `migrate`
  looks only at `usage_records`, so it takes the table name as an argument and
  serves both tables.
- **Reads**: the SELECTs of `Query` and `Reprice` read
  `COALESCE(runtime,'gem-agent')`, `COALESCE(backend,'')`,
  `COALESCE(backend_kind,'vertex')` and `COALESCE(location_assumed,0)`.
- **Writes**: `upsertSQL` gains the four columns and their values.
- **`IngestState` / `SetIngestState`** also handle `first_resumed`. The interface
  becomes `IngestState(path) (offset int64, ok bool, ps collect.ParseState, err
  error)` and `SetIngestState(path string, size, mtime, offset int64, ps
  collect.ParseState) error`. NULL is returned as `Known: false` (the signal for
  the scan in §2.2), and `Known: false` is written as NULL.
- **Detecting mis-ingested records** (decision 3 as revised 2026-11-30; §5 item
  3): add `store.CountGemAgentRowsBySessionReadOnly(path string, ids []string)
  (int, error)` — not a `Store` method but a function that opens the store file
  read-only.
  - It counts the rows with `COALESCE(runtime,'gem-agent') = 'gem-agent'` and
    `session_id IN (ids)`. In a store of the shape before this version (no
    `runtime` column) every row counts as gem-agent's. It never migrates.
  - `ids` are the `SessionID`s of the files `doctor` finds with `Discover` under
    the nagent root. One or more is reported. A long `ids` is counted in chunks of
    500, to stay under SQLite's limit on bound variables.
  - Even read-only, SQLite creates `-shm` and `-wal` when it opens a WAL
    database. So with no `-wal` (no writer, nothing uncheckpointed to miss) the
    file is opened `immutable=1`, creating nothing; with a `-wal` the sidecars
    already exist and `mode=ro` creates nothing new.
- **Unchanged**: existing rows' keys, `cost_usd` and `location`. `Upsert` stays
  `DO NOTHING` and never deletes a row.

### 2.5 cost and ingest: pricing and ingest

- **`cost.ComputeRecord`**: returns `Cost{}` (0) when `Priced(rec.BackendKind)` is
  false. The rate lookup, which strips the publisher prefix, is reached only when
  it is true.
- **Unpriced warnings**: `ingest.Run` and `ingest.Reprice` count a record only
  when `Priced(kind) && !tbl.Known(model) && Billable(model)`.
- **`ingest.Run(st, roots []collect.Root, tbl, host)`**: per root, `Discover`;
  per file, `IngestState` → `ParseFrom` → price → `Upsert` →
  `SetIngestState(…, ParseState)`.
  - On the path for a file with nothing appended (today's `newOffset == offset &&
    len(recs) == 0` exit; `core/ingest/ingest.go:82-84`), `SetIngestState` is
    still called when the scan learned a new `ParseState`.
  - A failed `Discover` on one root does not stop the other. It is kept in
    `Result.RootErrors map[string]string` (root name → error text); the `ingest`
    command prints it and exits non-zero when there is any. Today a failed
    `Discover` returns at once (`ingest.go:67-70`).
- **`Reprice`**: prices from the stored `backend_kind` and `location`. Non-Vertex
  rows stay at 0 (`ComputeRecord` returns 0, so 0 rows change).

### 2.6 aggregate: scope and the JSON contract

- **Scope**: `type Scope string` (`vertex` | `openai` | `all`) and the pure
  function `Partition(recs, scope) (in, out []PricedRecord)`.
  - `vertex`: the records for which `Priced(kind)` is true.
  - `openai`: the records with `kind == "openai"`.
  - `all`: every record; `out` is empty.
  - `ParseScope` rejects any other value.
- **`Row`** gains `NonVertexRecords int \`json:"non_vertex_records"\`` and
  `NonVertexTokens int64 \`json:"non_vertex_tokens"\``, without `omitempty`. They
  count the records for which `Priced(kind)` is false. `cost_usd` stays the sum of
  stored costs; non-Vertex costs are 0, so it is the sum of the Vertex part.
- **`Summary`** gains, both without `omitempty`:
  - `Excluded map[string]KindCount \`json:"excluded"\``, where `KindCount{Records
    int \`json:"records"\`; Tokens int64 \`json:"tokens"\`}`, keyed by the kind of
    the `out` records. Written as `{}` when empty (never nil);
  - `LocationAssumedRecords int \`json:"location_assumed_records"\``: the `in`
    records with `LocationAssumed`.
  - The function becomes `Summarize(in, out []PricedRecord, loc)`.
- **`Unpriced`**: `Priced(kind) && Billable(model) && cost == 0 && HasTokens()`.
- **Dimensions**: add `ByRuntime`, `ByBackend` and `ByBackendKind`. An empty
  `backend` shows as `(none)`; the others use `orUnknown` as today.
  `ParseDimensions` and its error message list them.
- **Tokens**: the tokens in `excluded` and `non_vertex_tokens` are counted with
  `BilledTokens()`, the same count as the billed-token budget.

### 2.7 cmd: commands

- **Shared**: `registerConfigFlags` gains `--nagent-sessions-root`, and
  `cf.roots(cfg)` returns the two `Root` values. The overlap check is §2.1.
- **`report`**: gains `--backend-kind` (default `vertex`), and partitions after
  `load`.
  - Rows, `--compare` and `--dense` use `in`. `--compare` loads the previous
    period separately through `load`, so `load` partitions, and both periods get
    the same scope.
  - `--summary` is `Summarize(in, out, loc)`.
  - Tables add a NON-VERTEX column when the scope is not `vertex`. A row with
    `Records == NonVertexRecords` shows COST as `n/a`.
  - When `excluded` is non-empty, one line follows the table, in the form
    `excluded: openai N calls, X tokens`. In the `vertex` scope it adds "not in
    the Vertex cost"; in another scope, "outside --backend-kind" (what was left out
    may be Vertex). When every row is non-Vertex, the TOTAL row's COST is `n/a`
    too.
  - `--compare` prints, under the table, one line each for what the current and
    the previous period left out, and adds `excluded` (decision 5's shape, `{}`
    when empty) to each period in JSON (`current`, `previous`) (§5 item 2).
- **`sessions` and `watch`**: gain `--backend-kind` and count `in`. `watch`'s total,
  its count and the N of `+N rec` count `in` too, and its baseline and delta lines
  add the left-out count when there is one (§5 item 1).
- **`budget`**: always measures the `vertex` scope; no flag is added.
  - **Not in the ADR**: the budget watches the Vertex bill, so changing its scope
    has no meaning. It does not open a way to set a budget over unbilled tokens.
  - What was left out is shown in one line in the table and as `excluded` in
    `budget --json` (decision 5's shape, `{}` when empty, always written) (§5
    item 1). The GUI ignores unknown keys, so an older GUI does not break.
- **`ingest`**: reads both roots. Its output adds `files scanned` per root and
  `SkippedFiles`.
- **`verify`**: reads both roots.
  - Rows gain `runtime`, `kind_unknown` and `location_assumed`; the table gains
    RUNTIME, KIND-UNKNOWN and LOC-ASSUMED.
  - It fails only when it read no transcript at all. Files skipped because they
    start with `nagent:` are listed in the table as `skipped: key prefix` but not
    counted (§5 item 4).
  - The explanation lines add what LOC-ASSUMED and KIND-UNKNOWN mean.
    LOC-ASSUMED is not a failure and does not change the exit code.
- **`doctor`**:
  - `sources:` shows two lines, each with the root, its state, its `Origin` and its
    count. Both environment variables are shown.
  - An overlap is shown as `[OVERLAP]`.
  - Files under the gem-agent root skipped because they start with `nagent:` are
    counted in a `[note   ]` (ADR-0002 decision 2).
  - A mis-ingest found by §2.4 is shown as a `[note   ]`. The store is opened
    read-only: no migration, no write. In a store of the shape before this version
    (no `runtime` column) every row counts as gem-agent's. When the store cannot be
    opened or counted, a `[note   ]` says it could not be checked (§5 item 3).
- **Help**: the first line says "from gem-agent and nagent transcripts".

### 2.8 Errors and inputs

- **Values from transcripts**: `backend`, `backend_kind` and `location` are
  written by the operator's own runtime, and are shown in tables as `project` and
  `model` are today. No new sanitising is added.
- **Length**: the per-line cap (`maxLineBytes`) is unchanged.
- **Unknown values**:
  - An unknown `backend_kind` value (say `anthropic`) has `Priced` false, so it is
    not priced and appears in `excluded` under its own name.
  - An unknown value for `--backend-kind` is an error.

## 3. Test design

The oracles are hand-written synthetic transcripts (`testdata/`) and values
computed by hand from the rate table's constants. No real transcript enters the
repository.

| Component | Tests | What decides the expected result |
|---|---|---|
| platform and config | Environment, config and flag precedence with `Origin`; loading a config that has `nagent_sessions_root` | The inputs in the table and the expected `Root` |
| collect (overlap) | Equal, nested, equal through a symlink, differing only in case, siblings; one root missing | The layout of a temporary directory |
| collect (parsing) | `Runtime`, `Backend` and the key prefix from a nagent header and usage records; a file starting with `nagent:` under the gem-agent root is counted, not read; records built from a gem-agent transcript have the same keys, costs and `location` as with the previous build | Synthetic JSONL |
| collect (resume) | Records before and after `resumed`; starting at `offset > 0` uses the stored `FirstResumed`; when `Known` is false the scan finds it; a file that shrank and is reread from 0 discards the stored value; gem-agent files are not scanned | Synthetic JSONL and byte offsets |
| resolve | One record for each of `ResolveKind`'s four steps and `ResolveLocation`'s four steps; a record with an empty `backend` does not match step 2 | A table per step |
| store | Build a DB in the previous build's shape, open and migrate it; existing rows read as `gem-agent`, `vertex`, `""` and 0, and their keys, costs and `location` do not change; NULL in the new `ingest_state` column | The SELECT before and after migration match |
| store (detection) | Only rows ingested as gem-agent whose session ID matches a nagent one are counted; `nagent:` rows and rows with other session IDs are not; `ids` longer than 500 | The rows inserted |
| cost and ingest | Ingesting a file with nothing appended twice scans it once (the result is stored); `ingest` fails on overlapping roots; a failed `Discover` on one root is kept in `RootErrors` while the other is ingested; kind=openai is 0 and not in the unpriced warning; with a synthetic table that lists `google/gemma-…` at a Vertex price, kind=openai still gets none; kind=unknown with a model absent from the table is warned about | A synthetic table |
| ingest (reprice) | Non-Vertex rows stay at 0 and 0 rows change; the stored `location` applies the 1.1×; `location_assumed` rows are priced as global and keep their mark | Hand computation from the table's constants |
| aggregate | `Partition` for the three scopes; kind=openai never appears in `unpriced_*` even in the `all` scope (`Unpriced`); `cost_usd` and `non_vertex_*` for a mixed row; `excluded` as `{}` when empty and `location_assumed_records` at 0 both present in JSON; `--group-by backend` shows existing rows as `(none)` | String comparison of the JSON |
| cmd (§5) | `excluded` in `budget --json` (`{}` when empty) and its table line; `watch`'s `+N rec` and count follow the scope and add the left-out count; `excluded` for both periods of `--compare`; `doctor` does not change the store (a pre-migration DB has no new columns after it) and says when it could not check; `verify` fails when only skipped files exist; the TOTAL of an all-non-Vertex table is `n/a`; the left-out line under `--backend-kind openai` | Command output and the DB's columns |
| cmd | An unknown `--backend-kind` value fails; the previous period of `report --compare` gets the scope too; `verify` passes with one root empty and fails with both empty; `doctor`'s `[OVERLAP]`, skipped-file count and mis-ingest note; `budget` does not count out-of-scope records | The commands' output |

## 4. Development plan

Each step is one commit (`feat:` / `test:` / `docs:`) with its tests in the same
commit. A step is complete when `make test` and `make vet` pass and the step's
tests from §3 exist.

| Step | Content | Completion |
|---|---|---|
| Phase 1 | This document (en and ja), one independent pass, the author's approval | Approved |
| 2-1 | platform, config, `resolveRoots`, `CheckOverlap` | §3 platform and config, and overlap |
| 2-2 | model: `ResolveKind`, `ResolveLocation`, `Priced`, librarian, the `UsageRecord` fields | §3 resolve |
| 2-3 | collect: the header's `uses`, the usage-record fields, the key prefix, `ParseState`, skipped files | §3 collect |
| 2-4 | store: columns, `ingest_state`, migration, `CountGemAgentRowsBySession` | §3 store |
| 2-5 | cost and ingest: pricing, warnings, two roots, reprice | §3 cost and ingest |
| 2-6 | aggregate: scope, `Row`, `Summary`, dimensions | §3 aggregate |
| 2-7 | cmd: flags, each command, help. README / README.ja, AGENTS.md, CLAUDE.md, `config.example.toml`, CHANGELOG (unreleased section), including that an older CLI stops on `nagent_sessions_root` | §3 cmd; document pairs in step |
| 2-8 | Checks on real data (never writing to the author's DB) | The three below |
| 2-9 | Independent implementation pass (one before release, one over the fix diff) | Findings triaged and applied |
| Release | CONVENTIONS release steps, CLI only | Public assets checked, tap, umbrella |

Step 2-8 has three checks, each with its DB under a working `HOME`:

1. **Migrating the existing DB**: open a copy of the author's `usage.db` with the
   new build. `report --summary --json`'s `total_usd`, `total_tokens` and `records`
   match before and after migration.
2. **nagent's records**: ingest both roots into a new DB.
   - `verify` shows 0 CHECKSUM-NG.
   - `excluded.openai.records` equals the number of kind=openai records at that
     time.
   - `location_assumed_records` equals the number of Vertex records that match
     none of steps 1–3 of `ResolveLocation` in §2.3.
   - The expected values are counted from the transcripts by a small script
     separate from ingest; on 2026-11-30 they were 21 and 13.
3. **gem-agent's records**: a DB ingested from the gem-agent root alone and one
   ingested from both roots give the same gem-agent totals.

**Dependencies (not steps of this plan)**: if nlink-jp/nagent#1 puts `location`
in the usage record, step 1 of §2.3 takes effect unchanged. The GUI's display and
its bundle update are decided by the GUI repository in
nlink-jp/gem-usage-lens-gui#1.

**Bounds of the independent passes** (ADR-029): the Phase 1 pass asks once
"does this document carry every decision of ADR-0002 into the implementation,
without contradicting it?". A finding outside the design goes to the author as a
design change request. The implementation pass asks "does the code follow this
document?", once before release and once over the fix diff.

## 5. Changes after the implementation pass (2026-11-30, the author's decision)

The independent implementation pass (step 2-9) found four points this design had
left open. None changes a decision of ADR-0002; each decides how one is carried
out.

1. **`budget` and `watch` also show what was left out.** Decision 5 says what is
   left out is always counted and shown, but this design showed it only in
   `report`, `--summary` and `sessions` (the README said otherwise). Shown as in
   §2.7.
2. **`--compare` shows what each period left out.** As in §2.7.
3. **`doctor` opens the store read-only.** Checking does not migrate the user's DB
   or write its WAL. Not being able to check is reported apart from finding
   nothing. As in §2.4 and §2.7.
4. **`verify` counts only the transcripts it read.** A root holding only skipped
   files does not pass. As in §2.7.
