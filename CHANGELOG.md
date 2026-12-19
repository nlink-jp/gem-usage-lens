# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.4.1] - 2026-12-19

### Added

- **Gemini Helium** (`gemini-helium`, generally available 2026-12-18) is
  priced: $1.50 input / $7.50 output per 1M tokens on the global endpoint,
  cached input $0.075 (0.05× input — it is a row of the pricing page's Gemini 4
  table, though its id has no "4"), non-global at 1.1×, Grounding with Google
  Search at $14 per 1,000 Grounding Queries, no long-context tier. This is a
  list price, not a promotional one. Calls recorded before this update were
  stored at $0; run `gem-usage-lens reprice` once to price them — with this
  version: the GUI ingests with the CLI it bundles, and a `daemon` job runs
  the binary it was installed from, so until both are updated they keep
  storing Helium calls at $0 (and an older binary's reprice would undo the
  correction).
  As for 4 Hydrogen, the page lists a **cache write** price for Helium ($1.875
  per 1M tokens) "effective January 12, 2027"; it is not in the table.

### Changed

- The built-in table is re-verified on 2026-12-19 against the Gemini 4 and
  Gemini 3 sections and the grounding table: every other row is unchanged.
  The Standard table still prints no output row for Gemini 3 Flash Preview;
  its $3.00 is carried forward. Two kinds of row are listed and not added, and
  show as unpriced if they ever appear: **Gemini Titanium** ($6 / $30), whose
  access is restricted to selected partners and whose model id is not published;
  and the **Cyber Permissive** rows of 4 Neon (the row read as "Neon Cyber" on
  2026-12-01, now printed as "Gemini 4 Neon Cyber Permissive"), 4 Carbon and
  4 Argon — separate allowlisted model ids, outside the promotion.

### Fixed

- **What Google Search grounding fed back is no longer billed.** A
  `web_search` call's tool prompt (`toolUsePromptTokenCount`) was priced at the
  input price, but the pricing page's grounding table says "Input tokens
  provided by Grounding with Google Search … are not charged". It is now free;
  the $14 per 1,000 Grounding Queries charge is unchanged, and URL context's
  tool prompt (`web_fetch`) still bills as input. Every `web_search` record
  read here so far carried a tool prompt of 0, so no stored cost changes.
  `ingest`, `verify` and the README say so where they said a tool prompt
  bills as input.
- `budget --limit-tokens` (and the MCP `get_budget` `limit_tokens`) described
  the limit as prompt + output + thoughts; it has always measured the total
  Vertex counts, the tool prompt included. The help and README now say so.
- The README's `report` example lacked the TOOL column the command prints.

## [0.4.0] - 2026-12-17

### Added

- **`gem-usage-lens mcp`** — a read-only MCP server over stdio, so an agent can
  read the stored usage: `get_summary`, `get_report` (a page at a time),
  `get_budget` and the manual `get_usage` (ADR-0003). It never ingests or writes,
  and works where nothing can be written. Answers carry project paths and
  session ids to the provider of the agent's model; see the README.
- Each `ingest` that read every root is recorded in the store (one-row table
  `ingest_runs`), also when nothing was new, so that an answer can tell "nothing
  was used" from "nothing was ingested". The table is created by itself.

### Fixed

- **A date whose midnight the clocks skip (Chile, Cuba, Egypt) was read as 23:00
  of the day before.** `--since`, `--until`, `today` and `month` then took in an hour of
  the previous day or left out the last hour of their own, and `--dense` began a
  day early or lost its last day. The budget month was off
  likewise when its 1st was such a date. A date now begins at the clock change.
- Opening the store while another process read it did not wait for the lock, and
  `ingest` could fail with `database is locked`. It now waits up to 5 seconds.
- `report --dense --group-by day` never ended over a date the time zone left out
  (Samoa, 30 December 2011).
- `budget` far from its limit could give an `exhaustion_at` centuries in the past
  on amd64 (Linux, Windows). It is now `null`, as on arm64.
- `--dense` by the hour could lose the last hour where the clocks change by half
  an hour (Lord Howe Island).
- `--since=-5d` was read as five days in the future, so `report` printed an
  empty result and exited 0. A negative relative range, or one over a century,
  is now an error.
- `--until today` stopped at today's midnight and left today out. It now runs to
  the end of today, as a date written out does, and `--until month` to the end
  of this month.
- `report --compare` counted the records of the boundary second in both
  periods. The previous period now ends one second before the current one
  begins, and is exactly as long.
- A sessions root that exists but cannot be read was taken for an empty one, and
  `ingest` reported success. It is now an error naming the root; the other root
  is still ingested. A root that does not exist stays normal.
- A sessions root that is itself a symlink was never entered, so nothing under
  it was ingested.
- A `config.toml` in a directory this process may not read was passed over, so
  the built-in prices and no budget applied without a word. It is now an error
  naming the file.
- On Windows the store's path was handed to SQLite as `file://C:…`, which names
  a host instead of a drive. It now has the leading slash. Checked by a test of
  the path's form, not on a Windows machine.

## [0.3.2] - 2026-12-03

### Added

- `intake` — nagent's evaluator at intake (nagent design §15.7) — is a known
  call source. Its calls were already read, priced and shown under
  `--group-by source`; the README now says what they are.

### Fixed

- **A transcript whose header names no project — or that has no header —
  takes its project from the `.project` marker.** nagent's evaluator at intake (under the project's
  `worker/`) and its measuring tool write only usage records, so their rows
  were stored with no project and could not be told apart by `--group-by
  project` or chosen with `--project`. The marker in the transcript's directory
  is read — or, under `worker/`, the one in the directory above — as untrusted
  data: a regular file (not followed through a symlink, opened without
  blocking), at most 4 KiB, its first line, UTF-8 with no control or formatting
  characters (bidi overrides, zero-width characters, a BOM). A header's project
  still wins; the same rule applies to gem-agent, whose headers always name one. Rows an earlier version stored without a
  project are named by the next `ingest`, which prints how many (`project
  named:`); a row with a project is never changed, and a row whose transcript
  is gone keeps an empty project. Totals, sources, the budget and the JSON keys
  are unchanged; `--group-by project` moves those rows from the empty key to
  their project (docs/en/intake-usage-design.md).

## [0.3.1] - 2026-12-01

### Changed

- **Gemini 4 Carbon and Gemini 4 Argon are priced at $4.00 input / $20.00
  output per 1M tokens from 2026-12-01** (cached input $0.20, 0.05× input;
  non-global 1.1×). The promotional $2 / $10 (credits back on net spend) ran
  through 2026-11-30; the pricing page lists the new rows "Starting December 1,
  2026" with no extension. The new price is appended as a period from midnight
  US Pacific Time (`2026-12-01T00:00:00-08:00`, 17:00 in Japan) and calls
  before it keep the promotional price (ADR-0001). Calls made after the
  boundary but ingested by an earlier version were stored at the old price;
  run `gem-usage-lens reprice` once to correct them — with this version: the
  GUI ingests with the CLI it bundles, and a `daemon` job runs the binary it
  was installed from, so until both are updated they keep storing new Carbon
  and Argon calls at $2 / $10 (and an older binary's reprice would undo the
  correction).
- The built-in table is re-verified on 2026-12-01 against the Gemini 4 and
  Gemini 3 sections and the grounding table: every other row is unchanged.
  The Standard table still prints no output row for Gemini 3 Flash Preview;
  its $3.00 is carried forward as on 2026-11-19. Gemini 4 Neon stays at its
  list price ($3 / $15) — it never had a promotional price. The page now also
  lists a Gemini 4 Neon Cyber row (same prices as Neon), which is not added —
  no gem-agent or nagent setup here uses it, and it shows as unpriced if it
  ever appears rather than being priced silently.

### Fixed

- **`models` and `doctor` name a config key that is a snapshot alias or a
  publisher-qualified id of a model whose price changes, whatever it sets**
  (ADR-0001 Decision 5). Such a key (`gemini-4-carbon-001`,
  `google/gemini-4-argon`) is its own entry starting from the standard
  modifiers and $0 prices, so one that set only a multiplier priced every call
  under that id at $0 and did not follow the 2026-12-01 change — and, being a
  known id, drew no unpriced warning. Only a key that set input or output was
  named before. The note names the model to key the override as.

## [0.3.0] - 2026-11-30

### Added

- **nagent's transcripts are read** beside gem-agent's, into the same store
  (ADR-0002), so a month in which both were used has one budget — as it has
  one Vertex bill. nagent's root is `$NAGENT_STATE_DIR/sessions`, else
  `~/.local/state/nagent/sessions`; override it with `--nagent-sessions-root`
  or `[sources] nagent_sessions_root`. Both roots are read on every run, a
  missing one is skipped, and overlapping roots are refused. nagent's record
  keys start with `nagent:`; gem-agent's keep their form, so an existing
  `usage.db` keeps working without a rebuild.
- **Only Vertex calls are priced.** A nagent use on an OpenAI-compatible
  server (`kind = "openai"`, usually a local LLM) is counted but never priced,
  never warned about as unpriced, and never given a Vertex price — not even a
  `google/gemma-…` id that would match one with `google/` stripped.
  `report`, `sessions`, `watch` and `budget` count Vertex calls by default
  and always print what they left out (`--compare` for each period, `watch`
  beside its counts); `--backend-kind openai|all` (report,
  sessions, watch) shows the others with a `NON-VERTEX` column and `n/a` cost.
  `budget` always measures the Vertex calls.
- **Regions per call.** nagent records only the main profile's region, so a
  Vertex call on another profile, or after a resume, is priced as global and
  counted as `location_assumed_records` (`LOC-ASSUMED` in `verify`).
- JSON: rows carry `non_vertex_records` / `non_vertex_tokens`; the summary
  carries `excluded` (kind → records and tokens, `{}` when empty) and
  `location_assumed_records`; `budget --json` and each period of
  `report --compare --json` carry `excluded`. All are written even at zero;
  existing keys are unchanged.
- `--group-by runtime`, `backend` and `backend_kind`.
- `verify` reads both roots and fails only when it read no transcript (files it
  skips are listed, not counted); `doctor` shows both roots with where each came
  from, overlapping roots, and — reading the store read-only — rows a previous
  build stored as gem-agent's from nagent's root.
- `librarian` is a known call source.

### Fixed

- The store's path is taken literally: a `?` or `#` in it (in the home
  directory's name, say) used to be read as the start of the driver's
  parameters, and the store was created somewhere else.

### Changed

- `nagent_sessions_root` is a new config key: a `gem-usage-lens` older than
  this version stops on it as unknown. Update every copy that reads the same
  config (the GUI bundles its own CLI).

## [0.2.5] - 2026-11-19

### Added

- **Gemini 4 Neon** (`gemini-4-neon`, generally available 2026-11-18) is
  priced: $3.00 input / $15.00 output per 1M tokens on the global endpoint,
  cached input $0.15 (0.05× input, the Gemini 4 ratio), non-global at 1.1×,
  Grounding with Google Search at $14 per 1,000 Grounding Queries, no
  long-context tier. This is a list price, not a promotional one. Calls
  recorded before this update were stored at $0; run `gem-usage-lens reprice`
  once to price them.
  As for Hydrogen, the pricing page lists a **cache write** price for Neon
  ($3.75 per 1M tokens) "effective January 12, 2027". It is not in the table,
  for the same reasons: it is not in force, and gem-agent's transcripts do not
  record cache-write tokens.
- The built-in table is re-verified against the Vertex AI pricing page
  (`VerifiedOn` 2026-11-19): no price the page prints has changed. The
  Standard table still prints no output row for Gemini 3 Flash Preview; its
  $3.00 is kept, and the Priority and Batch output rows read the same day
  ($5.40, $1.50) still derive from it.

### Changed

- The README now says that a higher input price for audio is not modelled:
  Gemini 3 Flash Preview ($1.00) and Gemini 3.1 Flash-Lite ($0.50) list one,
  and gem-agent's usage records do not break input tokens down by modality,
  so all input is priced at the text / image / video rate.
- `make package` runs `govulncheck ./...` first (`make vuln`) and stops on a
  finding, so a release cannot be built past one.
- `make vuln` — and so `make package` — scans every platform in `PLATFORMS`,
  with the environment `build-all` builds each with. It scanned the host's
  build alone, so an advisory in a Linux- or Windows-only package could not
  stop a release.

## [0.2.4] - 2026-11-13

### Added

- **Gemini 4 Hydrogen** (`gemini-4-hydrogen`, generally available) is priced:
  $1.50 input / $7.50 output per 1M tokens on the global endpoint, cached
  input $0.075 (0.05× input, the Gemini 4 ratio), non-global at 1.1×,
  Grounding with Google Search at $14 per 1,000 Grounding Queries, no
  long-context tier. This is a list price, not a promotional one. Calls
  recorded before this update were stored at $0; run `gem-usage-lens reprice`
  once to price them.
  The pricing page also lists a **cache write** price for Hydrogen ($1.875
  per 1M tokens) "effective January 12, 2027". It is not in the table: it is
  not in force, and gem-agent's transcripts do not record cache-write tokens,
  so the lens has nothing to price with it yet.
- The built-in table is re-verified against the Vertex AI pricing page
  (`VerifiedOn` 2026-11-13): no price the page prints has changed. The
  Standard table no longer prints an output row for Gemini 3 Flash Preview;
  its $3.00 is kept, and the Priority and Batch rows read the same day
  ($5.40, $1.50) still derive from it.

### Changed

- The README now says two things it left out: the cached-input factor is per
  model (0.05 for the Gemini 4 models, as priced since v0.2.3), and requests
  that fail are not counted. From 2026-11-13 Google charges a Gemini 4
  completion longer than 32K tokens for its retrievable tokens even when the
  request ends in a timeout; gem-agent writes a usage record only for a
  response it received, so such a charge is on the invoice and not in the
  lens.

## [0.2.3] - 2026-11-11

### Added

- **Gemini 4 Carbon** (`gemini-4-carbon`, GA 2026-11-10) is priced: $2.00 input /
  $10.00 output per 1M tokens on the global endpoint, cached input $0.10
  (0.05× input), non-global at 1.1×, Grounding with Google Search at $14 per
  1,000 Grounding Queries — the same row values as Gemini 4 Argon, with no
  long-context tier.
  $2 / $10 is the promotional price through 2026-11-30, provided as 50%
  credits back on net spend. Google lists $4 / $20 from 2026-12-01, which —
  like every scheduled price (ADR-0001) — is added once it has happened.
  Gemini 4 Carbon Cyber Permissive (no promotional price) is not added; it shows as unpriced if it ever appears.
- The built-in table is re-verified against the Vertex AI pricing page
  (`VerifiedOn` 2026-11-11): no Gemini 3 price changed.

### Fixed

- **Gemini 4 Argon's cached input was priced at twice the page's figure.** The
  pricing page lists cached input for the Gemini 4 models at $0.10 per 1M
  tokens against $2.00 input — 0.05× — while v0.2.1 gave Argon the Gemini 3
  ratio of 0.1× ($0.20). The table now carries 0.05× for Gemini 4, and the
  table test pins the cached-input price of every model as the page prints it.
  Run `gem-usage-lens reprice` (or Reprice in the GUI) to correct Argon calls
  already in the store; their cost goes down.

## [0.2.2] - 2026-11-04

### Changed

- **The config file is read by nlink-jp/toml** (v0.1.1) instead of the
  third-party `BurntSushi/toml`, so the tool carries no TOML code from
  outside the organization. The file reads as before: unknown keys are still
  refused, each named in the error.

## [0.2.1] - 2026-10-14

### Added

- **Gemini 4 Argon** (`gemini-4-argon`, GA 2026-10-13) is priced: $2.00 input /
  $10.00 output per 1M tokens on the global endpoint, cached input at 0.1×,
  non-global at 1.1×, Grounding with Google Search at the same $14 per 1,000
  Grounding Queries as Gemini 3. The page has no long-context tier for it, so
  one flat rate is exact. $2 / $10 is the promotional price through
  2026-11-30, provided — like the Flash models' introductory price — as 50%
  credits back on net spend, so Cloud Billing shows the full charge and a
  separate credit. Google lists $4 / $20 from 2026-12-01, which — like every
  scheduled price (ADR-0001) — is added once it has happened. Gemini 4 Argon
  Cyber Permissive (allowlist-only) is not added; it shows as unpriced if it
  ever appears.
- The built-in table is re-verified against the Vertex AI pricing page
  (`VerifiedOn` 2026-10-14): no Gemini 3 price changed.

### Fixed

- A model id with Google's publisher qualification — `google/gemini-4-argon`,
  or a resource name ending in `publishers/google/models/gemini-4-argon` — is
  priced as the model it names. gem-agent records the model name as written in
  its config, Vertex accepts these forms, and they were reported as unpriced
  ($0). Run `gem-usage-lens reprice` once to price calls already stored under
  such an id. Another publisher's model stays unpriced. A `config.toml`
  override keyed by the qualified id is still its own entry; key it by the
  plain id (`gemini-4-argon`).

## [0.2.0] - 2026-09-29

### Added

- **Prices are dated: each call is priced at the rate in force when it was
  made** (ADR-0001). A model's prices are now periods, each starting at an
  instant, and `ingest` and `reprice` both use the record's own timestamp. This
  is what lets a list-price change be recorded without rewriting history: the
  new price is appended as a period and `reprice` corrects only the calls from
  that instant on. Before, the only way to record a change was to overwrite the
  price, and the next `reprice` then applied it to every earlier call too.
  Google lists Gemini 3.8 / 3.7 / 3.6 Flash at $1.50 / $7.50 from 2027-01-01
  (now $0.75 / $3.75, introductory); the table still states only prices in
  force, so that period is added once the change has happened — until that
  update, calls after 2027-01-01 are recorded at the current price, and
  `reprice` corrects them afterwards. No stored cost changes with this release.
- `models` prints one row per price period with a `FROM` column, and stars the
  period in force when a model has more than one. `models --json` keeps
  `models` (model → the rates in force now, unchanged shape) and adds
  `schedule` (model → every period, `from` = RFC 3339 start or `""`).
- `models` and `doctor` name a config override that erases a price change:
  config has no dates, so an `input_per_mtok` / `output_per_mtok` override
  applies at every date. The `config.example.toml` example that set a new list
  price through config is replaced — doing that would reprice every earlier
  call at the new rate.
- The built-in table is re-verified against the Vertex AI pricing page
  (`VerifiedOn` 2026-09-29): no price in force changed. Gemini 3.8 Flash Cyber
  (allowlist-only, no function calling) is not added.

### Fixed

- **`make verify-release` now fails closed.** Its last block chained unzip, the
  packaged binary's `--version` and `spctl` with `&&` and ended the whole chain
  in `|| true`, so a zip that did not unpack or a binary that did not run exited
  0 and the upload proceeded. Each step is now judged on its own, the packaged
  binary's `--version` must contain the tag being released, and only the
  informational `spctl` line may be ignored. Matches the org template
  (CONVENTIONS.md §Code Signing → Verifying a release).
- **The Linux archives no longer carry macOS file metadata.** macOS `tar` wrote
  each bundled file's extended attributes (`com.apple.provenance`, and a Dropbox
  attribute where the tree is synced) into the `.tar.gz` twice: as AppleDouble
  `._` members, which GNU tar extracts as stray `._<name>` files beside the real
  ones, and as `LIBARCHIVE.xattr.*` / `SCHILY.xattr.*` pax headers, which it
  reports as unknown keywords. `make package` now archives with
  `COPYFILE_DISABLE=1 tar --no-xattrs`; each setting stops one of the two.
  Archives already published still carry them; the files themselves are
  unaffected.

### Internal

- `make verify-release` also judges each Linux archive: no AppleDouble or other
  macOS metadata members — listed with `--options 'tar:!mac-ext'`, because a
  plain macOS listing folds `._` members away — no extended attributes as pax
  headers, and exactly the canonical binary, `README.md` and `LICENSE`, compared
  in the C locale.
- The Linux-archive check in `make verify-release` reads each archive's pax
  headers with Python's `tarfile` instead of grepping the decompressed stream,
  which also matched file text that names the keywords (a bundled CHANGELOG,
  for one).

## [0.1.4] - 2026-09-05

Follows gem-agent ADR-0071 (v0.66.0): session ids are UUID v4 and `/clear`
opens a new transcript. The transcript layout, header and `usage` record are
unchanged, so parsing and dedup needed no change (verified on 128 transcripts
spanning v0.55–v0.68 with zero checksum mismatches); what broke was the
`sessions` listing, whose id-ordered rows were chronological only because the
old ids were timestamps.

### Added

- `first_record` / `last_record` on every row of `report --json` and
  `sessions --json`: the bucket's earliest and latest model call (RFC 3339,
  whole seconds, in the `--tz` location; written always, `""` when no record
  in the bucket had a timestamp). Additive to the GUI contract
- `--sort time` (ascending by first record) for `report` and `sessions`;
  refused together with `--dense`, whose filler rows have no record
- `sessions` prints STARTED and LAST columns, and takes `--tz`

### Changed

- `sessions` sorts by `time` by default (was `key`): UUID ids sorted after
  every timestamp id and in hex order among themselves, and no longer said
  when the session ran. `--sort key` is still available
- A conversation `/clear`ed in gem-agent ≥ v0.66.0 shows as two session rows,
  one per transcript, as in gem-agent's own listing

## [0.1.3] - 2026-09-03

### Added

- `gemini-3.8-flash` (released 2026-09-02) in the built-in rate table:
  global $0.75 / $3.75 per 1M tokens, cached input $0.075 — the same
  introductory price as 3.7 / 3.6 Flash through 2026-12-31. As before, the
  scheduled 2027 price is not pre-written; it lands at a later sync

### Changed

- Grounding with Google Search is charged at **$14 per 1,000 Grounding
  Queries** (was $35 per 1,000). The $35 figure is the Gemini 2.x row of the
  pricing page; the Gemini 3 row, which every model in this table belongs
  to, says $14 with 5,000 queries per month at no charge. The free tier is
  not modelled (the cost is a list-price equivalent) and one charge per
  `web_search` call remains a lower bound, since a prompt may issue more
  than one query. Run `reprice` to apply the new rate to stored history
- Rate table verification date is 2026-09-03

## [0.1.2] - 2026-09-03

### Fixed

- The `tool_prompt` bucket is derived only when the key is **absent** from
  the record (a transcript written before gem-agent ADR-0066 / v0.62.0).
  A present `tool_prompt` is taken as written, zero included — so a
  record that says zero and does not balance is counted as `CHECKSUM-NG`,
  not silently re-labelled `TOOL-DERIVED`. Previously the key was read as a
  plain integer and an explicit zero was indistinguishable from a missing
  key
- `riskbook_learn` (gem-agent's `/riskbook learn` draft call, recorded
  since v0.62.0) joins the known sources

## [0.1.1] - 2026-09-03

### Fixed

- Calls that used a built-in tool (Google Search grounding, URL context)
  failed the accounting checksum: the API's `total` includes
  `toolUsePromptTokenCount` — tool results fed back to the model as input —
  which gem-agent does not write. The remainder is now derived as the
  `tool_prompt` bucket (exact: it is the only unwritten one), billed at the
  input price, shown as the `TOOL` column / `tool_prompt_tokens` field, and
  counted by `verify` as `TOOL-DERIVED` instead of `CHECKSUM-NG`. Existing
  stores gain the column on open and are corrected by `reprice`.

## [0.1.0] - 2026-09-03

Initial release — the gem-agent counterpart of claude-usage-lens.

### Added

- `ingest`: incremental, idempotent load of gem-agent transcripts
  (`~/.local/state/gem-agent/sessions`, or `$GEMAGENT_STATE_DIR/sessions`)
  into a SQLite store. Records are keyed by file + byte offset; only complete
  lines advance the offset; the session header is re-read every pass.
- Accounting per gem-agent ADR-0057: thinking tokens bill at the output price,
  cached tokens are a discounted share of the prompt, and
  `prompt + output + thoughts == total` is checked on every record.
- Legacy transcripts (before ADR-0057) are ingested with source/model filled
  from the header and flagged `partial`; every report, `budget` and the JSON
  contract carry the count.
- `report`: group by hour / day / week / month / session / project / model /
  source, with `--since` (`month` included), `--dense`, `--sort`, `--top`,
  `--summary` (with `unpriced_records` / `unpriced_models` /
  `partial_records` / `checksum_mismatches`), `--compare`, `--tz`, `--json`.
- `budget`: calendar-month budget on both bases (USD and billed tokens) with
  warning / critical thresholds and a linear pace forecast; `--json` is the
  GUI contract.
- Built-in Vertex AI rate table (global endpoint, verified 2026-09-02): Gemini
  3.7 / 3.6 / 3.5 Flash, 3.5 / 3.1 Flash-Lite, 3 Flash preview. Per-model
  cache-read multiplier, per-request grounding charge on `web_search` calls,
  and a non-global region multiplier from the session header's `location`.
- `reprice`, `models` (with the table's verification date), `verify`
  (checksum + partial-file report; exits 1 on any mismatch), `doctor`, `watch`,
  `daemon` (launchd), `sessions`.
- `config.toml` searched at XDG → `~/.config` → Application Support:
  `[sources]`, `[pricing.models]` (partial overrides inherit), `[budget]`.
