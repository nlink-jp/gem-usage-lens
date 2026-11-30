# ADR-0002: Read nagent's transcripts — one tally of the Vertex spend of both runtimes

| Field | Value |
|-------|-------|
| Status | Accepted |
| Date | 2026-11-30 |
| Binds | gem-usage-lens |
| Decision makers | nlink-jp maintainers |
| Triggered by | nagent, which merges gem-agent and lagent, has been released (v0.1.x). nagent's RFP §4 "Dependencies" names, as this repository's work, making gem-usage-lens read nagent's transcripts and usage records |

## Context

### nagent's records

nagent builds its transcript format on gem-agent's (nagent RFP §2, design §6.3).
Where it writes, and what it adds:

- **Location**: `$NAGENT_STATE_DIR/sessions`, else `~/.local/state/nagent/sessions`.
  The layout below it is gem-agent's: `projects/<escaped path>/<UUID>.jsonl`.
- **Header (kind=`session`)**: `schema` is 2, as in gem-agent, so the header's
  `schema` cannot tell the runtimes apart. It gains `uses` — the assignment per
  use (main, risk, summary, librarian), each with `purpose`, `backend` (the profile
  name), `backend_kind` (`vertex` or `openai`) and `model`. Its `location` is
  **the main profile's** (nagent `cmd/startup.go:354`; `/clear` in
  `cmd/live.go:468`), and is empty when main is kind=openai.
- **A resume does not rewrite the header**: it appends to the same file and writes
  a `resumed` record that carries only the version (nagent
  `internal/session/session.go:328-370`, `cmd/sessions.go:165-176`). Main's
  location can be changed per launch with `GOOGLE_CLOUD_LOCATION` /
  `NAGENT_LOCATION` (nagent `internal/config/config.go:868-873`), so calls after a
  resume may bill in a region other than the header's.
- **Usage record (kind=`usage`)**: gem-agent's fields plus `purpose`, `backend`
  and `backend_kind`. All 12 paths in nagent that write a usage record name their
  purpose, and the logger fills that use's profile in (`session.go:399-405`), so
  each record carries its own `backend_kind`.
- **No transcripts are copied**: `nagent import` copies neither transcripts nor
  usage records (nagent design §4.1). One call never appears under both roots.

### Today's gem-usage-lens measured against nagent's records

The author's nagent transcripts were read with `--sessions-root` by the local
development build after v0.2.4 (v0.2.4 and v0.2.5 differ only in the rate table;
parsing and tallying are the same), into a store kept apart from the author's own.
As of 2026-11-30: 15 files, 42 usage records (21 kind=vertex, 21 kind=openai).

- **Parsing works unchanged.** `verify` found 0 CHECKSUM-NG.
- **Not found by default, and one root per run.** The only default root is
  gem-agent's. While both gem-agent and nagent are in use there is no way to put
  both into one tally — against one Vertex bill.
- **Local models are warned about as unpriced.** kind=openai
  `thinkingmachines/inkling-2-mini` and `google/gemma-4-26b-a4b` count as unpriced,
  and the GUI's warning mark never clears. Worse, the rate lookup strips Google's
  publisher prefix (`google/`; `core/pricing/table.go:215-235`), so if the Vertex
  table ever lists `gemma-4-26b-a4b`, calls run on the local machine silently get a
  Vertex price.
- **For many Vertex calls the region is not in the record.** Of the 21
  kind=vertex records, only 8 have the same backend as main, so that the header's
  `location` applies. The other 13 are risk and summary calls in sessions whose
  main is kind=openai, and nothing in the record says where they billed; the lens
  prices them as global. When main and risk use Vertex profiles in different
  regions, or main's region changed at a resume, the header's region is applied
  silently. Non-global regions cost 1.1×, so all of these are priced wrong.
- **No breakdown by runtime or backend.**

## Decision

1. **Read two named roots, `gem-agent` and `nagent`, every time.**
   - Each default follows that runtime's own rule: gem-agent
     `$GEMAGENT_STATE_DIR/sessions`, else `~/.local/state/gem-agent/sessions`;
     nagent `$NAGENT_STATE_DIR/sessions`, else `~/.local/state/nagent/sessions`.
   - Overrides: config `[sources]` keeps `sessions_root` (gem-agent's root, as
     today) and gains `nagent_sessions_root`; the flags are `--sessions-root` and
     a new `--nagent-sessions-root`.
   - A missing root is not an error, so a machine that runs only one of the two
     works as it is. `verify` fails only when neither root has a transcript (today
     it fails at zero; `cmd/commands.go:786-788`).
   - **The two roots must not overlap.** Both are resolved through symlinks and
     compared; when they are the same or one lies inside the other, `ingest` and
     `doctor` fail. Overlapping roots would count one file twice under two keys.
   - `doctor` prints both roots and where each came from (default, environment,
     config, flag).

2. **Keep gem-agent's keys; prefix nagent's alone.**
   - A nagent record's key is `nagent:<relative path>@<byte offset>`.
   - A file under the gem-agent root whose relative path starts with `nagent:` is
     not read; it is counted and shown by `verify` and `doctor`. gem-agent never
     makes such a name, but `Discover` picks up any `*.jsonl` under the root, so
     the absence of collisions is held by structure.
   - The existing `usage.db` keeps working without a rebuild. `ingest_state` is
     keyed by absolute path and needs no change.

3. **Add four store columns** through `addedColumns`:
   - `runtime`: `gem-agent` or `nagent`;
   - `backend`: the profile name;
   - `backend_kind`: the kind decision 4 resolved — `vertex`, `openai` and so on,
     with `unknown` stored for a record whose kind could not be resolved;
   - `location_assumed`: 1 when decision 6 assumed the region.

   Existing rows stay NULL and read, via `COALESCE`, as `gem-agent`, `""`,
   `vertex` and 0. Every row in the author's store was ingested from the gem-agent
   root, so this reading is right for it. Up to v0.2.5, though, nagent's records
   could be ingested as gem-agent records by pointing `--sessions-root` or config
   at nagent's root; such rows are not read again by a new build, because their
   `ingest_state` is at end of file. `doctor` counts the rows whose `runtime` is
   gem-agent (NULL included) and whose session ID equals the file name (a UUID)
   of a transcript under the nagent root, and reports when there is one or more.
   Session IDs are UUIDs, so the two runtimes never match by chance. The report
   does not go away while a new build keeps ingesting nagent's records (revised
   2026-11-30; see "Revisions" below).

4. **Price only Vertex calls.** Each record's `backend_kind` is resolved in order:
   1. the usage record's `backend_kind`;
   2. the `backend_kind` of the header's `uses` entry for the record's `purpose`;
   3. `vertex` for a record under the gem-agent root;
   4. otherwise `unknown`.

   By kind:
   - `vertex`: priced from the rate table as today; the publisher prefix is
     stripped only here.
   - anything but `vertex` and `unknown` (`openai`, and every kind yet to come):
     not priced. `cost_usd` is stored as 0, but the record is not counted as
     unpriced — not in the `ingest` or `reprice` warnings, the GUI's mark, or
     `unpriced_*`.
   - `unknown`: treated as Vertex — priced when the rate table knows the model,
     warned about as unpriced as today when it does not. For a budget monitor,
     counting too much is safer than counting too little. `verify` counts these in
     a KIND-UNKNOWN column. nagent as written today never produces one.

5. **Default tallies are Vertex calls only, and what is left out is always
   counted.**
   - **Scope**: `report`, `sessions`, `budget`, `watch`, `--summary` and
     `report --compare` count, by default, the rows with
     `COALESCE(backend_kind,'vertex') IN ('vertex','unknown')`. Both budget bases
     (USD and billed tokens) are measured over that scope.
   - **Changing scope**: `--backend-kind vertex|openai|all` (default `vertex`,
     meaning `vertex` and `unknown`).
   - **Aggregated rows**: a row's `cost_usd` is the sum of its Vertex part only.
     JSON rows always carry `non_vertex_records` and `non_vertex_tokens` (0 in the
     default scope). Tables show a NON-VERTEX column only when the scope includes
     non-Vertex records; a row made only of non-Vertex records shows `n/a` for cost.
   - **What was left out**: the Summary JSON gains `excluded`, the records the
     scope left out, per kind, as `{"openai": {"records": N, "tokens": X}}`, and
     `{}` when there are none — never omitted. Table output shows it in one line
     when non-empty.
   - **Breakdown**: `--group-by` gains `runtime`, `backend` and `backend_kind`.
     Existing gem-agent rows have an empty `backend` and show as `(none)`.

6. **Resolve the region per record, and count the ones that could not be.** In
   order, storing the result in `location` and whether it was assumed in
   `location_assumed`:
   1. the usage record's `location` — which nagent does not write today; see the
      issue below;
   2. the header's `location` (it is the main profile's), when all three hold:
      - the record's `backend` is not empty;
      - it equals the `backend` of main in the header's `uses`;
      - the record comes before the file's first `resumed` record;
   3. for a gem-agent record, the header's `location`, as today;
   4. otherwise priced as `global`, with `location_assumed` set to 1.

   `verify` gains an assumed-region column (LOC-ASSUMED). The Summary JSON gains
   `location_assumed_records`, written even at zero.

   An issue will propose to nagent that the usage record itself carry `location`:
   the logger can fill it like `backend`, which makes it right per use and after a
   resume. It is filed after the author has checked the wording (ADR-025). That is
   nagent's decision, not a phase of this ADR. Until then steps 2 and 4 apply and
   the assumed count is on screen.

7. **What the GUI gets is a JSON contract.** The GUI (gem-usage-lens-gui) is a
   separate repository and this ADR does not bind it. What this ADR decides is the
   JSON contract the GUI reads:
   - Summary gains `excluded` (the shape in decision 5) and
     `location_assumed_records` (an integer), both always written;
   - Row gains `non_vertex_records` and `non_vertex_tokens`, always written;
   - existing keys keep their names, types and meaning. `cost_usd` and billed
     tokens now cover the Vertex scope, which for today's gem-agent rows is the
     same value as before.

   The GUI ignores unknown keys, so an older GUI bundling the new CLI does not
   break. How to show these — which period's Summary, in what words — is the GUI
   repository's decision. Since the GUI ingests every minute through its bundled
   CLI, an issue also tells the GUI repository that a new CLI release needs a new
   bundle.

8. **Keep the name.** What the tool measures is Vertex Gemini spend, and nagent
   does not change that. Renaming would move the tap formula and cask, the bundle
   ID and the store's location, for nothing gained. The descriptions change: the
   first line of the help, README / README.ja, the overviews in CLAUDE.md and
   AGENTS.md, and `config.example.toml` say "from gem-agent and nagent
   transcripts".

9. **Add `librarian` to the call-source constants.** gem-agent has written it
   since gem-agent ADR-0083, but the constants in `core/model/types.go:13-22` lack
   it. The string passes through, so the tallies are right, but the constant list
   disagrees with the values actually written.

## Consequences

- The author's `usage.db` stays in use without a rebuild; gem-agent records' keys,
  costs and regions do not change (pinned by tests).
- The month's budget counts the Vertex calls of gem-agent and nagent as one — the
  same scope as the Vertex bill.
- **Note: writing `nagent_sessions_root` in the config stops an older CLI on an
  unknown key.** The strict decoding is intended and stays; CHANGELOG and README
  say so.
- Tests needed:
  - both roots are read and each gets its key form; a file under the gem-agent
    root starting with `nagent:` is counted, not read;
  - `ingest` and `doctor` fail on roots that are the same, nested, or the same
    through a symlink; `verify` with one root empty;
  - existing rows read as `gem-agent` / `vertex` and their costs do not move;
    `doctor` finds a store into which nagent records were ingested as gem-agent rows;
  - each step of decision 4's order: usage record, header `uses`, gem-agent root,
    `unknown`;
  - a kind=openai record is counted neither in the `ingest` and `reprice` unpriced
    warnings nor in `unpriced_*`, and its publisher prefix is not stripped —
    checked with a synthetic table that lists `google/gemma-…` as a Vertex model;
  - the default scope and the three `--backend-kind` values; `report --compare`
    and `budget` follow the scope; `excluded` written as `{}` when empty;
  - an aggregated row mixing Vertex and non-Vertex records: its `cost_usd` and
    `non_vertex_*`; `--group-by backend` shows gem-agent rows as `(none)`;
  - each step of decision 6's order; a record with an empty `backend` does not
    match step 2; a record after `resumed` does not match step 2; a usage record
    carrying `location`, checked with a synthetic record;
  - `reprice` leaves non-Vertex rows at 0 and uses the stored `location` and
    `location_assumed`.
- **Accepted: a future kind that is paid is not in the cost by default.** If a
  kind=openai profile points at a paid OpenAI-compatible service, this tool does
  not know its price; it measures Vertex spend and leaves that out. The left-out
  records and tokens are always shown (decision 5), so it is never a silent
  under-count.
- **Accepted: until nagent writes `location` in the usage record, many calls'
  regions are assumed.** In the author's records on 2026-11-30, 62% of Vertex
  calls (13 of 21) were assumed — the majority, not an edge case, so the issue
  should go out early. The error is at most the 1.1× non-global difference, and
  the count is on screen.
- lagent's transcripts are not read: lagent calls only local LLMs and has no
  Vertex spend.
- The gem-agent root stays read after gem-agent falls out of use: past months'
  tallies and `reprice` need it.

## Alternatives considered

- **A. A new lens for nagent.** Two rate tables, each price change made twice —
  the manual-porting leak that is the very reason nagent exists. The month's
  budget splits in two as well.
- **B. Cost display inside nagent.** gem-agent ADR-0057 kept the rate table and
  cost reporting out of the runtime on purpose; nagent inherits that, and its
  manual sends cost questions to this tool. Every price change would also need a
  nagent release.
- **C. Read nagent's local telemetry log.** It drops events when busy or at the
  daily cap, and deletes files older than `retain_days` (30 by default; nagent
  design §6.1, behaviour in §6.2). It cannot be the source of a cost tally; the
  transcript is the record of spend.
- **D. Re-key everything (prefix gem-agent's records too).** A uniform shape, for
  nothing gained.
- **E. Count local model calls at $0 in the totals.** Unbilled tokens would mix
  into the token totals and the billed-token budget. $0 reads as "it was free",
  which is wrong for a paid OpenAI-compatible service.
- **F. Leave them as unpriced.** The warning mark never clears, and a genuinely
  unpriced Vertex model would go unnoticed.
- **G. Switch to reading nagent's root alone.** A month like November, with both
  in use, would lose part of its budget, and past months could no longer be
  repriced.
- **H. Propose `location` in the header's `uses` to nagent.** The header is not
  rewritten at a resume, so calls after a resume that changed the region would
  still get a stale value. Writing it in the usage record is right in every case.

## Revisions

- **2026-11-30 (the day of acceptance)**: decision 3's detection of mis-ingested
  records changed from "the nagent root has `ingest_state` and there is no
  `nagent:` row" to matching session IDs, after a finding of the independent pass
  over the detailed design. Under the earlier condition, once a new build ingested
  any nagent record the second half turned false, and the report vanished while the
  mis-ingested rows stayed (the GUI ingests every minute, so almost at once). It
  also reported a store with no mis-ingest when the nagent root held only files
  without usage records. The author's decision.
- **Same day**: decision 1's line citation corrected to the current code
  (`cmd/commands.go:786-788`).

## References

- nagent RFP §2, §4; design §4.1, §6.1, §6.2, §6.3 (`lab-series/nagent/docs/en/`)
- nagent `internal/session/session.go` (`Header`, `UseRef`, `UsageRecord`, resume),
  `cmd/startup.go:354` and `cmd/live.go:468` (the header's `location` is the main
  profile's), `cmd/sessions.go:165-176` (resume), `internal/config/config.go:868-873`
  (the region environment variables)
- gem-agent ADR-0057 (usage records), ADR-0022 (state directory), ADR-0083
  (librarian)
- This repository's ADR-0001 (effective-dated prices; `reprice` looks up by the
  record's own time)
