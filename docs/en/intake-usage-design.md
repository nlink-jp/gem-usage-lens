# Reading the usage of nagent's evaluator at intake (source `intake`) — design

> Status: approved (2026-12-03). Q1: the project only (no per-perspective
> grouping); Q2: name the stored rows. Both the recommended options.
> Authority: nagent detailed design §15.7 "usage records (I9)" (nagent v0.7.1).
> nagent is not changed (ADR-025).

## 1. What is needed

nagent's worker judges a discovered task with one evaluator (a model call) per
perspective before it is taken. The evaluator's child opens one session record
in the state directory's sessions, in the same form as a worker's child, and
writes `usage` records (`source: "intake"`) and the id and perspective of the
entry it judged. The measuring tool (`tools/work/intakemeasure`) writes to the
same sessions under the project name `intakemeasure`. gem-usage-lens must be
able to read, aggregate and show this usage apart from the rest.

## 2. What was checked (2026-12-03, reading this machine's real records only)

### 2.1 Observed

- The measuring tool's records: six files under
  `sessions/projects/-…-nagent-intakemeasure/<uuid>.jsonl`, 837 `usage` lines.
  - **None of the files has a session header (`kind: "session"`).** Every line
    is `usage`.
  - Line shape: `{"source":"intake","purpose":"risk","backend":…,"backend_kind":"vertex","model":…,"prompt","output","thoughts","cached","tool_prompt","total"}`.
    No `location`.
  - The `.project` in the same directory holds the project's path
    (`…/nagent/intakemeasure`) on one line. In the six other project
    directories, `.project` held the same value as the header's `project`.
- A worker child's record: `sessions/projects/<proj>/worker/<uuid>.jsonl` (a
  task child, one file). It has a header with `project`. The `.project` is in
  the **parent** of `worker/` (`projects/<proj>/.project`).
- **No record of a worker's evaluator child (`intake` under `worker/`) exists
  on this machine yet.**

### 2.2 How gem-usage-lens handles it today (checked by reading the store read-only)

- The 837 lines are already ingested: `runtime=nagent`, `source=intake`, priced
  at the Vertex price ($2.60), zero checksum mismatches.
  - They show as `intake` under `report --group-by source`, can be selected with
    `--source intake`, and are in the budget (Vertex scope). The GUI's
    by-source view prints the value as is, so `intake` appears there too.
- **What is missing: the project is empty.** The project is taken only from the
  header's `project`, so rows from a header-less file are stored with
  `project=""`. Under `--group-by project` they are a nameless row, and
  `--project` cannot select them. The name `intakemeasure`, which nagent chose
  to set measuring apart, is lost in this tool's output.
- Region: neither a header nor the line's `location` says it, so the calls are
  priced global and counted as `location_assumed` (837 rows). This follows the
  rule that what the subject does not record is reported as not recorded
  (CONVENTIONS, "a measuring tool never changes what it measures") and is not
  changed. When nlink-jp/nagent#1 (a per-record `location`) lands, the current
  reading picks it up.

### 2.3 Read from nagent's code (not observed; treated as a hypothesis)

- The evaluator's child (`cmd/workerintake.go`) opens its file under `worker/`
  with `session.OpenWorker` and, per perspective, writes
  `{"kind":"intake","data":{"entry_id","run_id","perspective"}}`, calls the
  evaluator, and writes `usage` (`source: "intake"`, `purpose: "risk"`) when
  there was spend. It writes no message, so — as read — no header is written.
- When a call fails with no spend, only the `intake` line is left, with no
  `usage` after it.

## 3. Design

### 3.1 Take a header-less file's project from `.project` (required)

- Add to `collect` a function that decides a transcript's project, in order:
  1. the header's `project` (as before; a header that names one wins)
  2. when there is no header or its `project` is empty, the `.project` in the
     file's directory
  3. failing that, when the directory is named `worker`, the `.project` of its
     parent (where nagent design §13.4 puts it)
  4. otherwise empty (as today)
- `.project` is read as data from outside: up to 4 KiB (larger is not used),
  the first line only, surrounding space trimmed, not used when it is not UTF-8
  or holds a control character (Cc), a formatting character (Cf: bidi
  overrides, zero-width characters, a BOM) or a line or paragraph separator
  (Zl, Zp) (treated as empty). A symlink is not followed (a regular file by
  `Lstat`; it is opened without blocking (`O_NONBLOCK`, so a FIFO swapped in
  after the `Lstat` cannot hang ingest) and the file opened is checked with
  `SameFile` to be the one inspected). An unusable marker counts as absent and
  the next step is tried.
  - Added 2026-12-03: Cf / Zl / Zp and `O_NONBLOCK` came from the independent
    review (one pass) — an amendment after approval.
- The same rule applies to gem-agent and nagent (gem-agent's header always
  carries `project`, so its results do not change).

### 3.2 Name the project of rows already stored (decision Q2)

- Ingest never re-reads consumed bytes, so with 3.1 alone the existing 837 rows
  stay empty.
- Each time `ingest` passes a header-less file, it checks — reading only —
  whether that file's rows (keys in the `<KeyBase>@…` range) include one with
  `project = ''`, and if so names them with the project from 3.1
  (`UPDATE … WHERE project = ''`). A non-empty value is never overwritten.
  Idempotent.
  - It writes only when there is a row to name (the GUI's ingest every minute
    does not take the write lock each time).
  - `ingest` prints the count as a `project named:` line (not printed at 0).
  - Once the file is gone (a worker's records are removed after 90 days) the
    rows cannot be named. New rows are named from the start by 3.1, so only the
    rows that exist now are affected.
- What changes: in `--group-by project` and `--project`, the 837 rows ($2.60)
  move from "no name" to `…/nagent/intakemeasure`. Totals, by-source figures,
  the budget and the JSON shape do not change.

### 3.3 Make `intake` a known source

- Add `model.SourceIntake = "intake"` (nagent design §15.7). Pricing does not
  change (a Vertex evaluator call is priced like any call; the grounding charge
  is for `web_search` only).
- The README (en/ja) explains `intake` (the evaluator at intake) and that
  measuring shows under the project `intakemeasure`.

### 3.4 Per-perspective grouping (optional; decision Q1)

- Store the `perspective` of an `intake` line with the `usage` line after it
  (a column `intake_perspective` via `addedColumns`) and show it with
  `--group-by perspective`. It would show which perspective's evaluator costs
  most.
- The hard part: an ingest pass may fall between the `intake` line and the
  `usage` line (an evaluator call takes seconds; the GUI ingests every minute).
  When the `intake` line before a `usage` (`intake`) is not in this pass, the
  file would be re-read from the start to find it (an evaluator child's file
  covers one entry and is small).
- The measuring tool writes no `intake` lines, so its perspective would be empty.
- **Recommended: not now.** No real record of an evaluator child exists on this
  machine yet; its shape is only a hypothesis read from nagent's code
  (ADR-023). Design it as separate work once a worker has run evaluations and
  the records have been observed.

## 4. Not changed

- Existing JSON keys (`Row`, `Summary`, `budget.Status`). No GUI change needed.
- Pricing and budget arithmetic, the dedup key (file + byte offset), the
  region rules.
- `verify` lists a header-less file as `HEADER MISSING` (not a failure). That is
  a fact and stays.
- The nagent, gem-agent and GUI repositories.

## 5. Tests

- `collect`: a table test of the project decision (header present / no header
  plus a `.project` in the same directory / under `worker/` plus the parent's
  `.project` / no `.project` / a too-large, control-character or symlinked
  `.project` is not used / the header's `project` beats `.project`).
- `collect`: a synthetic evaluator-child file in the shape nagent's code writes
  (no header, `intake` → `usage`, an `intake` with no spend) is read; check the
  record count, source and project. Also the measuring tool's shape (no header,
  `usage` only).
- `store`: the fill names only empty rows, leaves non-empty rows, other files'
  rows and a file whose name starts with `<KeyBase>@` untouched, and returns 0
  the second time. (That it does not write when there is nothing to name cannot
  be told apart by a test from outside, so no test claims it.)
- `ingest`: rows stored with no marker present (empty project) are named by the
  `ingest` after the marker appears, even though the file did not change, and a
  third run names nothing. Rows from a file with a header do not change.
- `cmd`: the same flow through the CLI, checking the `project named: 1` line and
  the row of `report --group-by project --source intake --json`.
- On real records: `ingest` into a temporary store (`HOME` set to a temporary
  directory) and check that `report --group-by project --source intake` shows
  837 rows under `…/intakemeasure`; blank the project of that temporary store's
  `intake` rows, `ingest` again, and check that 837 rows are named and the next
  run names none. The user's store is not used.

## 6. Documentation

README.md and README.ja.md (source `intake`, the project of header-less files),
CHANGELOG.md, AGENTS.md's gotchas, and this design (en/ja).
