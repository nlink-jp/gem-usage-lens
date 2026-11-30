# nagent の記録を読む — 詳細設計と開発計画

| 項目 | 値 |
|---|---|
| 状態 | 承認済み（2026-11-30） |
| 日付 | 2026-11-30 |
| 概念設計 | [ADR-0002](adr/0002-read-nagent-transcripts.ja.md)（決定と代替案。この文書はそれを変えない） |
| 改訂 | 2026-11-30、実装の独立検証が見つけた設計の穴 4 件を、利用者の判断で埋めた（§5） |
| 対象 | gem-usage-lens の CLI。GUI は別のリポで、JSON の契約だけを決める（ADR-0002 決定 7） |

ADR-029 §5 により、公開済みの道具の変更は ADR で設計する。この文書は ADR-0002 を
実装に落とすための詳細設計と開発計画で、ADR に無いことを決めるときは「ADR に無い
決め」と書いて理由を添える。

## 1. 部品と流れ

```
platform / config ─→ cmd: 読む場所（Root）を 2 つ決める・重なりを確かめる
                          │
                          ▼
collect.Discover(root) ─→ collect.ParseFrom(path, root, state)
   見出し・uses・resumed を読み、記録ごとに種類・リージョンを決める（resolve）
                          │  model.UsageRecord（Runtime・Backend・BackendKind・LocationAssumed つき）
                          ▼
cost.ComputeRecord ─→ store.Upsert / ingest_state（first_resumed を覚える）
                          │
                          ▼
store.Query ─→ aggregate.Partition(範囲) ─→ Aggregate / Summarize / budget.Consume ─→ cmd の表・JSON
```

ADR-0002 の各決定は、次の部品に当たる。

| ADR-0002 | 部品 |
|---|---|
| 決定 1（2 つの場所・重なり・verify の 0 件） | §2.1 platform・config、§2.7 cmd |
| 決定 2（鍵・`nagent:` で始まるファイル） | §2.2 collect |
| 決定 3（列・前からある行・取り込み違いの検出） | §2.4 store、§2.7 doctor |
| 決定 4（種類の決め方・値段の付け方） | §2.3 resolve、§2.5 cost・ingest |
| 決定 5（範囲・集約した行・`excluded`・内訳） | §2.6 aggregate、§2.7 cmd |
| 決定 6（リージョン・LOC-ASSUMED） | §2.3 resolve、§2.2 collect（resumed）、§2.7 verify |
| 決定 7（JSON の契約） | §2.6 aggregate |
| 決定 8（説明の文） | §4 開発計画の段 2-7 |
| 決定 9（librarian） | §2.3 model |

## 2. 部品ごとの詳細設計

### 2.1 platform・config：読む場所

- **入力**：環境変数 `GEMAGENT_STATE_DIR`・`NAGENT_STATE_DIR`、config の `[sources]`
  の `sessions_root`・`nagent_sessions_root`、フラグ `--sessions-root`・
  `--nagent-sessions-root`。
- **出力**：`collect.Root` を 2 つ。各 `Root` は `Name`（`gem-agent` | `nagent`）、
  `Path`、`KeyPrefix`（gem-agent は `""`、nagent は `"nagent:"`）、`Origin`
  （`default` | `env` | `config` | `flag`）を持つ。
- **手順**：
  - `platform.SessionsRoot()` を `platform.DefaultRoots()` に置き換え、2 つの既定と、
    環境変数から決まったかどうかを返す。定数は `GemAgentStateDirEnv`・`NagentStateDirEnv`。
  - 上書きの順は今と同じで、フラグ ＞ config ＞ 既定。`cmd.resolveRoots(def, cfg,
    flags)` を純粋関数にして、各 `Root` の `Origin` を決める。
  - `config.Sources` に `NagentSessionsRoot string \`toml:"nagent_sessions_root"\`` を
    足し、`config.NagentSessionsRoot(def)` を足す。
- **重なりの確かめ**：`collect.CheckOverlap(a, b Root) error`。
  - 各パスを `filepath.Abs` にしてから `filepath.EvalSymlinks` で解く。場所が無くて
    解けなければ、`Clean` した絶対パスのまま比べる。
  - 同じか、片方が `他方 + 区切り文字` で始まれば、2 つの名前とパスを挙げたエラーを
    返す。
  - 文字列で一致しなくても、長いほうのパスの先祖を順にたどり、`os.SameFile` で
    短いほうと同じものがあれば重なりとする。macOS の既定のファイルシステムは
    大文字と小文字を区別しないので、文字列の比較だけでは見逃すからである。
  - `ingest`・`watch`・`verify`・`doctor` が最初に呼ぶ。`doctor` はエラーを
    `[OVERLAP]` として出し、終了コードを 0 以外にする。
  - **ADR に無い決め**：ADR が名指ししたのは `ingest` と `doctor` だけだが、`watch` は
    取り込みを行い、`verify` は 2 つの場所を読むので、同じ二重の数えが起きる。そのため
    この 2 つでも確かめる。
- **上限**：`Discover` の 100 万件の上限は、場所ごとにかかる（今と同じ）。

### 2.2 collect：解析

- **見出し**：`rawHeader` に `Uses []rawUse` を足す。`rawUse` は `purpose`・
  `backend`・`backend_kind`・`model`・`location` を持つ。`location` は今の nagent は
  書かないが、nlink-jp/nagent#1 の形が決まらなくても読めるように受け口だけ置く
  （無ければ空）。`Header` に `Uses` と `MainBackend()`（purpose=main の backend、
  無ければ `""`）を足す。
- **使用記録**：`rawUsage` に `purpose`・`backend`・`backend_kind`・`location` を
  足す。
- **再開の位置**：ファイルの中で最初の `kind=resumed` の行の開始のバイト位置を
  `FirstResumed`（無ければ −1）として扱う。
  - **ADR に無い決め**：取り込みは差分だけを読むので、前の回で読み終えた部分の
    `resumed` は次の回には見えない。そこで、`ParseFrom` は
    `ParseState{FirstResumed int64; Known bool}` を受け取って返し、`ingest_state` に
    保存する（§2.4）。`Known` が偽なら「まだ知らない」、真で `FirstResumed` が −1
    なら「無い」。
  - 位置の決め方：
    - `ParseFrom` の中で `offset` を 0 に戻したあと（いまの、ファイルが縮んだときの
      扱い。`core/collect/parse.go:141-143`）を含め、読み始めが 0 なら、渡された値を
      捨てて `{−1, true}` から始める。
    - 読み始めが 0 より大きく `Known` が偽（この版より前に読み始めたファイル）なら、
      `[0, offset)` を 1 回だけ走査して見つける。
    - 走査するのは nagent の場所のファイルだけにする。gem-agent の記録は `backend` を
      持たず、§2.3 の段 2 に当たらないので、位置が要らない。gem-agent のファイルは
      `{−1, true}` として扱う。
  - 走査の結果は、そのファイルに追記が無くても保存する（§2.5）。保存しないと、
    追記の無いファイルを、取り込みのたびに走査しなおすことになる。
- **鍵**：`Root.KeyPrefix + RelKey(root, path) + "@" + 行の開始位置`。
- **読み飛ばすファイル**：gem-agent の場所の下で、`RelKey` が `nagent:` で始まる
  ファイルは読まない。`ingest.Result.SkippedFiles` と `verify` の行（NOTE に
  `skipped: key prefix`）で数える。
- **記録に付けるもの**：`Runtime`（`Root.Name`）、`Backend`、§2.3 で決めた
  `BackendKind`・`Location`・`LocationAssumed`。
- **解析の失敗**：今と同じく、壊れた行は飛ばし、ファイルの読み取りの失敗はその
  ファイルだけ飛ばす。

### 2.3 model・resolve：種類とリージョンの決め方

`core/model` に置く純粋関数。入力は記録・見出し・`Root.Name`・記録の位置・
`FirstResumed` で、ファイルや DB には触らない。

- **`ResolveKind`**（ADR-0002 決定 4 の順）：
  1. 記録の `backend_kind` が空でなければそれ。
  2. 見出しの `uses` の、記録の `purpose` に当たる項目の `backend_kind`。
  3. `Runtime == gem-agent` なら `vertex`。
  4. それ以外は `unknown`。
- **`Priced(kind) bool`**：`vertex`・`unknown`・`""`（前からある行）なら真。値段を
  付けるか、未価格として警告するか、既定の範囲に入れるかは、すべてこの 1 つの
  関数で決める。
- **`ResolveLocation`**（決定 6 の順）は `(location string, assumed bool)` を返す。
  `Priced(kind)` が偽なら `("", false)` を返す（Vertex 以外にリージョンは無い）。
  1. 記録の `location` が空でなければそれ。
  2. 記録の `backend` が空でなく、`hdr.MainBackend()` と同じで、かつ
     `FirstResumed < 0 || 行の位置 < FirstResumed` なら、見出しの `location`。
     ADR のとおり、見出しの `location` が空でもこの段で決まり、global として計算し、
     仮定には数えない。nagent の Vertex のプロファイルは location を必ず持つので、
     この場合は起きない。
  3. `Runtime == gem-agent` なら見出しの `location`（空なら今と同じく global として
     計算する。前からの規則なので仮定には数えない）。
  4. それ以外は `("", true)`。空は global として計算される（`IsGlobal("")` が真）。
- **呼び出し元の定数**：`SourceLibrarian Source = "librarian"` を足す。
- **`UsageRecord`** に `Runtime`・`Backend`・`BackendKind`・`LocationAssumed` を足す。

### 2.4 store：列と移行

- **`usage_records` に足す列**（`addedColumns`）：`runtime TEXT`・`backend TEXT`・
  `backend_kind TEXT`・`location_assumed INTEGER`。
- **`ingest_state` に足す列**：`first_resumed INTEGER`。今の `migrate` は
  `usage_records` しか見ないので、表の名前を引数に取る形にして両方の表に使う。
- **読み出し**：`Query` と `Reprice` の SELECT は
  `COALESCE(runtime,'gem-agent')`・`COALESCE(backend,'')`・
  `COALESCE(backend_kind,'vertex')`・`COALESCE(location_assumed,0)` を読む。
- **書き込み**：`upsertSQL` の列と値に、足した 4 つの列を加える。
- **`IngestState` / `SetIngestState`** は `first_resumed` も扱う。インターフェースは
  `IngestState(path) (offset int64, ok bool, ps collect.ParseState, err error)` と
  `SetIngestState(path string, size, mtime, offset int64, ps collect.ParseState) error`
  にする。NULL は `Known: false`（§2.2 の走査の合図）として返し、`Known: false` は
  NULL として書く。
- **取り込み違いの検出**（決定 3、2026-11-30 の改訂。§5 の 3）：
  `store.CountGemAgentRowsBySessionReadOnly(path string, ids []string) (int, error)`
  を足す。`Store` のメソッドではなく、store のファイルを読み取り専用で開く関数に
  する。
  - `COALESCE(runtime,'gem-agent') = 'gem-agent'` かつ `session_id IN (ids)` の行を
    数える。`runtime` の列が無い（この版より前の形の）store では、全行を gem-agent の
    ものとして数える。移行はしない。
  - `ids` は、`doctor` が nagent の場所の `Discover` で得たファイルの `SessionID`
    である。1 件以上なら知らせる。`ids` が多いときは、SQLite の変数の上限に掛から
    ないよう 500 件ずつに分けて数える。
  - 読み取り専用でも、WAL の DB を開くと SQLite は `-shm`・`-wal` を作る。そのため、
    `-wal` が無いとき（書いている人がおらず、取りこぼす未反映の分も無いとき）は
    `immutable=1` で開き、何も作らない。`-wal` があるときは付随のファイルが既に
    あるので、`mode=ro` で開いて何も新しく作らない。
- **変えないこと**：前からある行の鍵・`cost_usd`・`location`。`Upsert` は今と同じく
  `DO NOTHING` で、行を消さない。

### 2.5 cost・ingest：値段と取り込み

- **`cost.ComputeRecord`**：`Priced(rec.BackendKind)` が偽なら `Cost{}`（0）を
  返す。publisher 修飾を剥がす単価の検索は、真のときにしか呼ばれない。
- **未価格の警告**：`ingest.Run` と `ingest.Reprice` は、
  `Priced(kind) && !tbl.Known(model) && Billable(model)` のときだけ数える。
- **`ingest.Run(st, roots []collect.Root, tbl, host)`**：場所ごとに `Discover` し、
  ファイルごとに `IngestState` → `ParseFrom` → 価格 → `Upsert` →
  `SetIngestState(…, ParseState)`。
  - 追記の無いファイル（いまの `newOffset == offset && len(recs) == 0` で抜ける経路。
    `core/ingest/ingest.go:82-84`）でも、`ParseState` が走査で新しく分かったときは
    `SetIngestState` を呼んで保存する。
  - 片方の場所の `Discover` の失敗は、もう片方の取り込みを止めない。
    `Result.RootErrors map[string]string`（場所の名前 → エラーの文）に残す。
    `ingest` コマンドはそれを表示し、1 件でもあれば終了コードを 0 以外にする。
    いまは `Discover` の失敗で、そのまま戻っている（`ingest.go:67-70`）。
- **`Reprice`**：保存された `backend_kind`・`location` で計算する。Vertex 以外は
  0 のまま（`ComputeRecord` が 0 を返すので、変化は 0 件）。

### 2.6 aggregate：範囲と JSON の契約

- **範囲**：`type Scope string`（`vertex` | `openai` | `all`）と、純粋関数
  `Partition(recs, scope) (in, out []PricedRecord)`。
  - `vertex`：`Priced(kind)` が真のもの。
  - `openai`：`kind == "openai"` のもの。
  - `all`：すべて。`out` は空。
  - `ParseScope` は 3 つ以外の値をエラーにする。
- **`Row`** に `NonVertexRecords int \`json:"non_vertex_records"\``・
  `NonVertexTokens int64 \`json:"non_vertex_tokens"\`` を足す。`omitempty` は
  付けない。`Priced(kind)` が偽の記録を集約するときに数える。`cost_usd` は保存
  された金額の和のままで、Vertex 以外は 0 なので、Vertex の分だけの和になる。
- **`Summary`** に次を足す。どちらも `omitempty` は付けない。
  - `Excluded map[string]KindCount \`json:"excluded"\``：`KindCount{Records int
    \`json:"records"\`; Tokens int64 \`json:"tokens"\`}`。キーは `out` の記録の
    種類。空のときも `{}` を書く（nil にしない）。
  - `LocationAssumedRecords int \`json:"location_assumed_records"\``：`in` の記録の
    うち `LocationAssumed` のもの。
  - 関数は `Summarize(in, out []PricedRecord, loc)` にする。
- **`Unpriced`**：`Priced(kind) && Billable(model) && cost == 0 && HasTokens()`。
- **次元**：`ByRuntime`・`ByBackend`・`ByBackendKind` を足す。`backend` が空なら
  `(none)`、他は今と同じ `orUnknown`。`ParseDimensions` とエラー文の一覧も足す。
- **トークン**：`excluded` と `non_vertex_tokens` のトークンは `BilledTokens()` で
  数える。予算の課金トークンと同じ数え方である。

### 2.7 cmd：コマンド

- **共通**：`registerConfigFlags` に `--nagent-sessions-root` を足し、`cf.roots(cfg)`
  が 2 つの `Root` を返す。重なりは §2.1。
- **`report`**：`--backend-kind`（既定 `vertex`）を足す。`load` の後に `Partition`
  する。
  - 行・`--compare`・`--dense` は `in` を使う。`--compare` の前の期間は `load` が別に
    読み込むので、`load` の中で `Partition` して、両方の期間に同じ範囲を当てる。
  - `--summary` は `Summarize(in, out, loc)`。
  - 表は、範囲が `vertex` でなければ NON-VERTEX の列を足す。
    `Records == NonVertexRecords` の行は COST を `n/a` と出す。
  - `excluded` が空でなければ、表の下に `excluded: openai N calls, X tokens` の形で
    1 行出す。範囲が `vertex` なら「Vertex の費用に入らない」と添え、それ以外の範囲
    では「`--backend-kind` の範囲の外」と添える（外れたのが Vertex のこともある）。
    全行が Vertex 以外なら、TOTAL の行の COST も `n/a` と出す。
  - `--compare` は、今と前の期間それぞれの外した分を、表の下に 1 行ずつ出す。JSON の
    各期間（`current`・`previous`）に `excluded`（決定 5 の形、空なら `{}`）を足す
    （§5 の 2）。
- **`sessions`・`watch`**：`--backend-kind` を足し、`in` で数える。`watch` の合計と
  件数、`+N rec` の N も `in` で数える。`watch` は、外した分があれば baseline と
  差分の行にその件数を添える（§5 の 1）。
- **`budget`**：常に `vertex` の範囲で数える。フラグは足さない。
  - **ADR に無い決め**：予算は Vertex の請求に対する監視なので、範囲を変える意味が
    ない。課金されないトークンの予算を作れる口を開けない。
  - 外した分を、表では 1 行で、`budget --json` では `excluded`（決定 5 の形、空なら
    `{}`、常に書く）で出す（§5 の 1）。GUI は未知のキーを無視するので、古い GUI も
    壊れない。
- **`ingest`**：2 つの場所を読む。出力に場所ごとの `files scanned` と、
  `SkippedFiles` を足す。
- **`verify`**：2 つの場所を読む。
  - 行に `runtime`・`kind_unknown`・`location_assumed` を足す。表の列は
    RUNTIME・KIND-UNKNOWN・LOC-ASSUMED。
  - エラーにするのは、読んだ transcript が 1 件も無いときだけ。`nagent:` で始まるため
    読み飛ばしたファイルは、表には `skipped: key prefix` として出すが、件数には
    数えない（§5 の 4）。
  - 説明の文に LOC-ASSUMED と KIND-UNKNOWN の意味を足す。LOC-ASSUMED は失敗ではない
    ので終了コードは変えない。
- **`doctor`**：
  - `sources:` に 2 行出し、それぞれ場所・状態・`Origin`・件数を書く。環境変数は
    両方を出す。
  - 重なりがあれば `[OVERLAP]`。
  - gem-agent の場所の下で、`nagent:` で始まるために読み飛ばしたファイルがあれば、
    その件数を `[note   ]` として出す（ADR-0002 決定 2）。
  - §2.4 の取り込み違いを見つけたら `[note   ]` として出す。store は読み取り専用で
    開き、移行も書き込みもしない。`runtime` の列が無い（この版より前の形の）store では、
    全行を gem-agent のものとして数える。store を開けない・数えられないときは、
    「調べられなかった」と `[note   ]` で出す（§5 の 3）。
- **ヘルプ**：1 行目を「gem-agent と nagent の transcript から」に変える。

### 2.8 エラーと入力の扱い

- **transcript の値**：`backend`・`backend_kind`・`location` は運用者自身の
  ランタイムが書いた値で、表に出すのは今の `project`・`model` と同じ扱いである。
  新しい無害化は入れない。
- **長さ**：1 行の上限（`maxLineBytes`）は今のまま。
- **未知の値**：
  - 未知の `backend_kind` の値（例えば `anthropic`）は、`Priced` が偽なので値段を
    付けず、`excluded` に種類の名前のまま出る。
  - `--backend-kind` に未知の値を渡すとエラーにする。

## 3. 試験の設計

判定役は、手で書いた合成の transcript（`testdata/`）と、単価表の定数から手で
計算した値である。実の transcript はリポに入れない。

| 部品 | 試験 | 期待値を決めるもの |
|---|---|---|
| platform・config | 環境変数・config・フラグの順と `Origin`。`nagent_sessions_root` を含む config の読み込み | 表で与えた入力と、期待する `Root` |
| collect（重なり） | 同じ・入れ子・シンボリックリンクで同じ・大文字と小文字だけが違う・兄弟の 5 つ。片方が無いとき | 一時ディレクトリの構成 |
| collect（解析） | nagent の見出しと使用記録から `Runtime`・`Backend`・鍵の前置き。gem-agent の場所の下の `nagent:` で始まるファイルが読まれず数えられる。gem-agent の transcript から作る記録の鍵・金額・`location` が、前の版と同じになる | 合成の JSONL |
| collect（再開） | `resumed` の前後の記録。`offset > 0` で始めたときに、保存された `FirstResumed` が使われる。`Known` が偽なら走査で見つかる。ファイルが縮んで 0 から読み直すときは、保存値を捨てる。gem-agent のファイルは走査しない | 合成の JSONL と、バイト位置 |
| resolve | `ResolveKind` の 4 段と `ResolveLocation` の 4 段を、それぞれ 1 件ずつ当てる。`backend` が空の記録は段 2 に当たらない | 段ごとの表 |
| store | 前の版の形の DB を作り、開いて移行したあと、前からある行が `gem-agent`・`vertex`・`""`・0 として読まれ、鍵・金額・`location` が変わらない。`ingest_state` の新しい列の NULL | 移行の前と後の SELECT の一致 |
| store（検出） | gem-agent として入れた行のうち、nagent のセッション ID と一致するものだけが数えられる。`nagent:` の行や、別のセッション ID の行は数えない。500 件を越える `ids` | 入れた行 |
| cost・ingest | 追記の無いファイルを 2 回取り込んでも、走査は 1 回だけ（結果が保存される）。重なりがあれば `ingest` がエラーになる。片方の場所の `Discover` の失敗が `RootErrors` に残り、もう片方は取り込まれる。kind=openai が 0 で、未価格の警告に入らない。`google/gemma-…` を Vertex の単価で載せた合成の表でも、kind=openai には付かない。kind=unknown で表に無いモデルは警告される | 合成の表 |
| ingest（reprice） | Vertex 以外の行は 0 のままで、変化は 0 件。保存した `location` で 1.1 倍が掛かる。`location_assumed` の行は global のまま計算され、印も変わらない | 単価表の定数からの手計算 |
| aggregate | `Partition` の 3 つの範囲。`all` の範囲でも kind=openai が `unpriced_*` に出ない（`Unpriced`）。混ざった行の `cost_usd` と `non_vertex_*`。`excluded` が空で `{}`、`location_assumed_records` が 0 でも JSON に出る。`--group-by backend` で前からある行が `(none)` | JSON の文字列の照合 |
| cmd（§5） | `budget --json` の `excluded`（空でも `{}`）と表の 1 行。`watch` の `+N rec` と件数が範囲に従い、外した件数を添える。`--compare` の両方の期間の `excluded`。`doctor` が store を書き換えない（移行の前の形の DB で、開いた後も列が増えていない）・開けないときに「調べられなかった」と出す。読み飛ばしたファイルしか無いときに `verify` が失敗する。全行が Vertex 以外の表の TOTAL が `n/a`。`--backend-kind openai` の外した分の文 | コマンドの出力と DB の列 |
| cmd | `--backend-kind` の未知の値がエラーになる。`report --compare` の前の期間にも範囲が当たる。`verify` が、片方の場所が空なら通り、両方が空ならエラーになる。`doctor` の `[OVERLAP]`、読み飛ばしたファイルの件数、取り込み違いの知らせ。`budget` が範囲外の記録を数えない | コマンドの出力 |

## 4. 開発計画

1 段を 1 つのコミット（`feat:` / `test:` / `docs:`）にし、テストを同じコミットに
入れる。各段の完了条件は、`make test`・`make vet` が通り、その段の §3 の試験が
あること。

| 段 | 内容 | 完了条件 |
|---|---|---|
| Phase 1 | この文書（日英）と、独立検証（1 回）、利用者の承認 | 承認 |
| 2-1 | platform・config・`resolveRoots`・`CheckOverlap` | §3 の platform・config と重なりの試験 |
| 2-2 | model：`ResolveKind`・`ResolveLocation`・`Priced`・librarian・`UsageRecord` の項目 | §3 の resolve |
| 2-3 | collect：見出しの `uses`・使用記録の項目・鍵の前置き・`ParseState`・読み飛ばし | §3 の collect |
| 2-4 | store：列・`ingest_state`・移行・`CountGemAgentRowsBySession` | §3 の store |
| 2-5 | cost・ingest：値段・警告・2 つの場所・reprice | §3 の cost・ingest |
| 2-6 | aggregate：範囲・`Row`・`Summary`・次元 | §3 の aggregate |
| 2-7 | cmd：フラグ・各コマンド・ヘルプ。README / README.ja・AGENTS.md・CLAUDE.md・`config.example.toml`・CHANGELOG（未リリースの節）。古い CLI は `nagent_sessions_root` で止まることを書く | §3 の cmd。文書の対が揃う |
| 2-8 | 実データでの確かめ（作者の DB には書かない） | 下の 3 つ |
| 2-9 | 実装の独立検証（リリースの前に 1 回、直した差分に 1 回） | 所見を仕分けて反映 |
| リリース | CONVENTIONS のリリースの手順。CLI だけ | 公開資産の確かめ・tap・umbrella |

段 2-8 の確かめは 3 つで、どれも作業用の `HOME` に DB を置いて行う。

1. **前の DB の移行**：作者の `usage.db` の写しを新しい版で開く。移行の前と後で、
   `report --summary --json` の `total_usd`・`total_tokens`・`records` が一致する
   こと。
2. **nagent の記録**：両方の場所を新しい DB に取り込む。
   - `verify` の CHECKSUM-NG が 0 件。
   - `excluded.openai.records` が、その時点の kind=openai の件数と一致する。
   - `location_assumed_records` が、§2.3 の `ResolveLocation` の段 1〜3 のどれにも
     当たらない Vertex の件数と一致する。
   - 期待値は、取り込みとは別の小さなスクリプトで transcript から数える。
     2026-11-30 時点では 21 件と 13 件だった。
3. **gem-agent の記録**：gem-agent の場所だけを取り込んだ DB と、両方を取り込んだ
   DB で、gem-agent の分の合計が一致する。

**依存（この計画の段ではない）**：nlink-jp/nagent#1 で使用記録に `location` が入れば、
§2.3 の段 1 がそのまま効く。GUI の表示と同梱の更新は nlink-jp/gem-usage-lens-gui#1
で GUI のリポが決める。

**独立検証の範囲**（ADR-029）：Phase 1 の検証は「この文書は ADR-0002 の決定を
すべて、食い違いなく実装に落としているか」を 1 回だけ問う。設計の外の指摘は、
設計変更の要求として利用者に出す。実装の検証は「この文書どおりか」を、リリースの
前に 1 回と、直した差分に 1 回行う。

## 5. 実装の検証の後の変更（2026-11-30、利用者の判断）

実装の独立検証（段 2-9）が、設計が決めていなかった 4 点を見つけた。どれも ADR-0002
の決定を変えず、その実装の仕方を決めるものである。

1. **`budget` と `watch` も外した分を出す。** 決定 5 は「外したものは必ず数えて出す」
   としているが、この設計は `report`・`--summary`・`sessions` でしか出していなかった
   （README は出すと書いていた）。§2.7 のとおり出す。
2. **`--compare` は両方の期間の外した分を出す。** §2.7 のとおり。
3. **`doctor` は store を読み取り専用で開く。** 調べるために利用者の DB に移行や WAL の
   書き込みを起こさない。調べられなかったことと、該当が無いことを分けて出す。§2.4・
   §2.7 のとおり。
4. **`verify` は読んだ transcript だけを数える。** 読み飛ばしたファイルしか無い場所で
   成功しないようにする。§2.7 のとおり。
