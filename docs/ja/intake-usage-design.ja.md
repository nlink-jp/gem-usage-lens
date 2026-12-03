# nagent の取り込み時の評価（出どころ `intake`）の使用記録を読む — 設計

> 状態: 承認済み（2026-12-03）。Q1 は「プロジェクトだけ」（観点ごとの集計は入れない）、Q2 は「埋める」。どちらも推奨の案
> 正本: nagent 詳細設計 §15.7「使用記録（I9）」（nagent v0.7.1）。nagent は変えない（ADR-025）

## 1. 何が要るか

nagent の worker は、発見したタスクを取り込む前に、観点ごとの評価器（モデル呼び出し）で評価する。
評価の子は状態ディレクトリの sessions に worker の子と同じ形でセッションの記録を 1 つ開き、
`usage` の行（`source: "intake"`）と、評価した項目の id・観点を書く。測定の道具
（`tools/work/intakemeasure`）は同じ sessions に、プロジェクト名 `intakemeasure` で書く。
gem-usage-lens は、この使用を、ほかの使用と分けて読み・集計・表示できなければならない。

## 2. 確かめたこと（2026-12-03、この機械の本物の記録を読むだけで）

### 2.1 観察したもの

- 測定の道具の記録: `sessions/projects/-…-nagent-intakemeasure/<uuid>.jsonl` が 6 本、`usage` の行が 837。
  - **どのファイルにもセッションの見出し（`kind: "session"`）が無い**。全行が `usage`。
  - 行の形: `{"source":"intake","purpose":"risk","backend":…,"backend_kind":"vertex","model":…,"prompt","output","thoughts","cached","tool_prompt","total"}`。`location` は無い。
  - 同じディレクトリの `.project` に、プロジェクトのパス（`…/nagent/intakemeasure`）が 1 行で書いてある。ほかの 6 つのプロジェクトのディレクトリでも、`.project` の中身は見出しの `project` と同じだった。
- worker の子の記録: `sessions/projects/<proj>/worker/<uuid>.jsonl`（タスクの子、1 本）。見出しがあり、`project` が入っている。`.project` は `worker/` の**親**（`projects/<proj>/.project`）にある。
- **worker の評価の子の記録（`worker/` の下の `intake`）は、この機械にまだ無い**。

### 2.2 いまの gem-usage-lens の扱い（既存の store を読むだけで確かめた）

- 837 行はすでに取り込まれている: `runtime=nagent`・`source=intake`・Vertex の値段で計算済み（$2.60）・checksum の不一致 0。
  - `report --group-by source` に `intake` として出る。`--source intake` で絞れる。予算（Vertex の範囲）にも入っている。GUI の「出どころ別」も値をそのまま出すので `intake` が出る。
- **足りないもの: プロジェクトが空**。プロジェクトは見出しの `project` からしか取っておらず、見出しの無いファイルの行は `project=""` で入る。`--group-by project` では名前の無い行になり、`--project` で選べない。nagent が測定を `intakemeasure` という名前で分けた意味が、こちらの表示で消えている。
- 場所（region）: 見出しも行の `location` も無いので、Global の値段で計算し `location_assumed` として数えている（837 行）。nagent が書かないものは書かないと報告する規則（CONVENTIONS「測る道具は測る相手を変えない」）どおりで、変えない。nlink-jp/nagent#1（行ごとの `location`）が入れば、今の読み方で読む。

### 2.3 nagent のコードから読んだもの（観察ではない。仮説として扱う）

- 評価の子（`cmd/workerintake.go`）は `session.OpenWorker` で `worker/` の下にファイルを開き、観点ごとに `{"kind":"intake","data":{"entry_id","run_id","perspective"}}` を書いてから評価器を呼び、使用があれば `usage`（`source: "intake"`, `purpose: "risk"`）を書く。メッセージを書かないので、見出しは書かれないと読める。
- 呼び出しが失敗して使用が無いときは、`intake` の行だけが残り、`usage` は続かない。

## 3. 設計

### 3.1 見出しの無いファイルのプロジェクトを `.project` から取る（必須）

- `collect` に、トランスクリプトのプロジェクトを決める純粋な関数を足す。順は:
  1. 見出しの `project`（今までどおり。見出しがあればこれが勝つ）
  2. 見出しが無いか `project` が空なら、ファイルと同じディレクトリの `.project`
  3. それも無く、ディレクトリの名前が `worker` なら、その親の `.project`（nagent 設計 §13.4 の置き場所）
  4. どれも無ければ空（今と同じ）
- `.project` は外から来るデータとして読む: 4 KiB まで（超えれば使わない）、最初の行だけ、前後の空白を落とす、UTF-8 でないか、制御文字（Cc）・書式の文字（Cf：bidi の上書き・幅の無い文字・BOM）・行と段落の区切り（Zl・Zp）を含むなら使わない（空として扱う）。シンボリックリンクは辿らない（`Lstat` で普通のファイルだけ。待たずに開き（`O_NONBLOCK`。`Lstat` のあとに FIFO へ差し替えられても取り込みが止まらない）、開いたファイルが `Lstat` で見たものと同じかを `SameFile` で確かめる）。使えない印は無いものとして次の順へ進む。
  - 2026-12-03 追記：Cf・Zl・Zp と `O_NONBLOCK` は、独立したレビュー（1 回）の指摘で足した（承認後の設計の追補）。
- gem-agent・nagent の両方に同じ規則を当てる（gem-agent の見出しにはいつも `project` があるので、結果は変わらない）。

### 3.2 すでに入っている行のプロジェクトを埋める（要判断 Q2）

- 取り込みは読み終えたバイトを読み直さないので、3.1 だけでは既存の 837 行は空のまま残る。
- 案: `ingest` が見出しの無いファイルを通るたびに、そのファイルの行（キー `<KeyBase>@…` の範囲）で `project = ''` のものがあるかを読むだけで確かめ、あれば 3.1 のプロジェクトで埋める（`UPDATE … WHERE project = ''`）。空でない値は上書きしない。冪等。
  - 書き込みは、埋める行があるときだけ（GUI の毎分の取り込みで、毎回書き込みの錠を取らない）。
  - `ingest` は埋めた行の数を `project named:` の行で出す（0 のときは出さない）。
  - 元のファイルが消えたあと（worker の記録は 90 日で消える）は埋められない。新しい行は 3.1 で最初から埋まるので、問題になるのは今ある行だけ。
- 変わる数字: `--group-by project` と `--project` の結果で、837 行（$2.60）が「名前なし」から `…/nagent/intakemeasure` に移る。合計・出どころ別・予算・JSON の形は変わらない。

### 3.3 出どころ `intake` を既知の出どころにする

- `model.SourceIntake = "intake"`（nagent 設計 §15.7）を足す。値段の計算は変えない（Vertex の評価器の呼び出しは普通の呼び出しとして値段を付ける。grounding の加算は `web_search` だけ）。
- README（日英）の「出どころ」の説明に `intake`（取り込み時の評価）と、測定はプロジェクト `intakemeasure` に出ることを書く。

### 3.4 観点ごとの集計（任意。要判断 Q1）

- `intake` の行の `perspective` を、続く `usage` の行に結び付けて store に持ち（列 `intake_perspective` を `addedColumns` で足す）、`--group-by perspective` で出す案。どの観点の評価器に費用がかかっているかが分かる。
- 難しいところ: 取り込みが `intake` の行と `usage` の行の間で切れる（評価器の呼び出しは数秒かかり、GUI は毎分取り込む）。`usage`（`intake`）の前の `intake` の行がこの回に無いときは、ファイルの頭から読み直して直前の `intake` の行を探す（評価の子のファイルは項目 1 つ分で小さい）。
- 測定の道具の記録には `intake` の行が無いので、観点は空になる。
- **推奨は今回は入れない**: 評価の子の本物の記録がこの機械にまだ無く、形は nagent のコードから読んだ仮説だけである（ADR-023）。worker が実際に評価を走らせ、記録を観察してから、別の作業として設計する。

## 4. 変えないもの

- 既存の JSON の鍵（`Row`・`Summary`・`budget.Status`）。GUI の改修は要らない。
- 値段・予算の計算、重複の判定（ファイル＋バイト位置）、場所の推定の規則。
- `verify` は見出しの無いファイルを `HEADER MISSING` として一覧する（失敗ではない）。事実なので変えない。
- nagent・gem-agent・GUI のリポジトリ。

## 5. 試験

- `collect`: プロジェクトの決め方の表の試験（見出しあり／見出しなし＋同じディレクトリの `.project`／`worker/` の下＋親の `.project`／`.project` 無し／大きすぎる・制御文字・シンボリックリンクの `.project` は使わない／見出しの `project` が `.project` に勝つ）。
- `collect`: nagent のコードの形どおりの合成の評価の子のファイル（見出し無し、`intake` → `usage`、使用の無い `intake`）を読み、行数・出どころ・プロジェクトを確かめる。測定の道具の形（見出し無し、`usage` だけ）も。
- `store`: 埋める処理が空の行だけを埋め、空でない行・他のファイルの行・名前が `<KeyBase>@` で始まる別のファイルの行に触れず、2 回目は 0 を返すこと。（埋める行が無いときに書き込まないことは、試験で外から区別できないので、試験の主張にしない。）
- `ingest`: 印が無い状態で入れた（プロジェクト空の）行が、印ができたあとの `ingest` で埋まり、ファイルが変わっていなくても埋まり、3 回目は何もしないこと。見出しのあるファイルの行は変わらないこと。
- `cmd`: 同じ流れを CLI で通し、`project named: 1` の表示と、`report --group-by project --source intake --json` の行を確かめる。
- 本物の記録で: 一時の store（`HOME` を一時ディレクトリにして）に `ingest` し、`report --group-by project --source intake` が `…/intakemeasure` に 837 行を出すこと。その一時の store の `intake` の行のプロジェクトを空にして、もう一度 `ingest` すると 837 行が埋まり、次は何もしないこと。利用者の store は使わない。

## 6. 文書

README.md・README.ja.md（出どころ `intake`、見出しの無いファイルのプロジェクト）、CHANGELOG.md、AGENTS.md の「gotchas」、この設計の英語版 `docs/en/intake-usage-design.md`。
