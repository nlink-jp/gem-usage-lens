# gem-usage-lens

[gem-agent](https://github.com/nlink-jp/gem-agent) と
[nagent](https://github.com/nlink-jp/nagent)（Vertex AI Gemini）のセッション
transcript からトークン使用量とコストを集計する CLI。

どちらのランタイムも、モデル呼び出しごとに会計レコード（prompt / output / thinking /
cached のトークン数、モデル、どの処理が消費したか）を transcript に書きます。両方を
1 つの store に取り込むので、両方を使った月も、Vertex の請求と同じく予算は 1 本です。Vertex AI は
金額を返さないので、`gem-usage-lens` がそのレコードを読み、Vertex AI の定価を掛け、
ローカルの SQLite に蓄積して、日・セッション・プロジェクト・モデル・呼び出し種別で
集計します。**暦月の予算**とペース予測も持ちます。

[claude-usage-lens](https://github.com/nlink-jp/claude-usage-lens) の対です。
メニューバーアプリ [gem-usage-lens-gui](https://github.com/nlink-jp/gem-usage-lens-gui)
が同じデータを描画します。

> コストは transcript のトークン数に Vertex AI の**定価を掛けた換算値（notional）**です。
> 請求額ではありません（コミットメント割引・クレジット・端数処理は考慮しません）。
> 実際の請求は Cloud Billing を参照してください。

> macOS 版は **Developer ID 署名 + Apple notarization 済み**です。Linux / Windows 版は
> 未署名の experimental です。

## インストール

Homebrew（macOS, Apple silicon）:

```bash
brew install nlink-jp/tap/gem-usage-lens
```

または [Releases](https://github.com/nlink-jp/gem-usage-lens/releases) のアーカイブを
展開し、`gem-usage-lens` を PATH に置きます。

前提: gem-agent の transcript が `~/.local/state/gem-agent/sessions`（または
`GEMAGENT_STATE_DIR` 配下）に、nagent の transcript が `~/.local/state/nagent/sessions`
（または `NAGENT_STATE_DIR` 配下）にあること。片方だけでも構いません。認証情報・
ネットワークは不要です。

## クイックスタート

```bash
gem-usage-lens doctor            # transcript / config / store の解決先
gem-usage-lens ingest            # 追記分だけ取り込み（増分・冪等）
gem-usage-lens report --since 7d # 直近 7 日を日別に
gem-usage-lens budget --limit-usd 100
```

## コマンド

| コマンド | 内容 |
|----------|------|
| `ingest` | 前回以降に追記されたバイトだけを読み、store へ upsert。いつ実行しても安全。 |
| `report` | store を集計。`--since` / `--until` / `--group-by` / `--source` / `--model` / `--project` / `--sort` / `--top` / `--dense` / `--summary` / `--compare` / `--backend-kind` / `--tz` / `--json`。 |
| `budget` | 暦月予算の状態: 消費・残量・警告状態・ペース予測。`--limit-usd` / `--limit-tokens` / `--warn` / `--critical` / `--tz` / `--json`。 |
| `sessions` | セッションごとに 1 行。最初と最後のモデル呼び出し時刻つきで時系列順（既定 `--sort time` なので `--top N` 単独は古い方から N 件。大きい順は `--sort cost --top 10`）。`--backend-kind` / `--tz` / `--json`。 |
| `models` | 単価表（価格の期間ごとに 1 行、開始の瞬間つき）と検証日、config 由来のエントリ。 |
| `reprice` | 単価変更後（config または新ビルド）に蓄積済みコストを再計算。`--dry-run` で確認。 |
| `verify` | 2 つの場所の全 transcript の会計チェックサム（`prompt + output + thoughts + tool prompt == total`）を検査し、gem-agent ADR-0057 以前のファイルと、リージョンを仮定した nagent の呼び出しを列挙。読んだ transcript が 1 件も無いときだけ失敗（読み飛ばしたファイルは一覧に出すが数えない）。 |
| `doctor` | 2 つの sessions root（それぞれどこから決まったか）・config パス（無ければ探索した全パス）・store パスを表示。 |
| `watch` | ポーリングで継続取り込みし、コスト差分をライブ表示（`--interval 5s`、`--backend-kind`）。 |
| `mcp` | 蓄積した使用量をエージェントに読ませる。読み取り専用の MCP サーバー（stdio）。[MCP サーバー](#mcp-サーバー)を参照。 |
| `daemon` | `ingest` を定期実行する launchd ジョブの `install` / `uninstall` / `status`（macOS）。再ビルドされる開発ビルドではなく、インストール済みバイナリ（Homebrew / PATH）から登録してください。 |

`--since` は日付（`2026-09-01`）、日時（`2026-09-01T09:00`）、RFC 3339、相対
（`7d`）、`today`、`month`（当月 1 日）を受け付けます。`--until` も同じ書き方
で、その時点を含みます（日付だけ・`today`・`month` なら、その終わりまで）。日・月の境界は `--tz`
（既定 local）に従います。

### report

```
$ gem-usage-lens report --since 30d --group-by source
KEY                   RECORDS  PROMPT    CACHED    OUTPUT  THOUGHTS  TOOL   TOTAL     COST(USD)
main*                 924      93013003  75522739  331618  116003    0      93460624  $20.4605
risk                  102      117221    0         3151    15199     0      135571    $0.1567
web_fetch             3        1210      0         1820    0         9541   12571     $0.0149
web_search            5        257       0         2968    1947      0      5172      $0.1936
...
```

- **CACHED** は PROMPT のうちキャッシュから供給された分（内数。加算ではない）。
- **THOUGHTS** は思考トークン。出力単価で課金されます。
- **TOOL** は `toolUsePromptTokenCount`: 組み込みツール（検索グラウンディング・URL
  context）の結果がモデルへ入力として戻された分です。URL context（`web_fetch`）の分は
  入力単価で課金され、Google 検索グラウンディング（`web_search`）が戻した分は料金ページの
  記載どおり課金されません。gem-agent は
  v0.62.0 から `tool_prompt` として書きます。それ以前の transcript にはキーが無いので、
  `gem-usage-lens` が `total` の残差として導出します（`verify` では `TOOL-DERIVED`）。
- **TOTAL** は prompt + output + thoughts + tool prompt = Vertex が数える合計で、トークンの
  予算が測る数です（グラウンディングが戻した tool prompt は課金されませんが数えます）。
- `*` は gem-agent ADR-0057（2026-08-30）以前の transcript 由来のレコードを含む行。
  当時のファイルは risk / compaction の消費を記録していないので、その合計は下限値です。
- `intake` は nagent の取り込み時の評価です。worker の子が、発見したタスクを取り込む前に
  観点ごとに評価する呼び出しです（nagent 設計 §15.7）。ほかの呼び出しと同じく値段を付け、
  予算に入ります。この評価器を測る nagent の測定の道具も同じ出どころで記録し、
  プロジェクトは `…/intakemeasure` になるので、`--group-by project --source intake` で
  測定と実際の使用を分けて見られます。

`--summary` は稼働日数・日平均・ピーク日・30 日換算に加え、**`unpriced_records`**
（取り込み時に単価表に無かったモデルの $0 行数）を出します。[単価](#単価) を参照。

#### Vertex の呼び出しと、それ以外

nagent は、用途を OpenAI 互換のサーバー（`kind = "openai"` のプロファイル。たいていは
ローカルの LLM）で動かせます。値段を付けるのは **Vertex** の呼び出しだけなので、次の
ようになります。

- `report`・`sessions`・`watch`・`budget` は、既定で Vertex の呼び出しを数えます。
  外したものは必ず表示します。表や予算の下、`--compare` の各期間、`watch` の件数の
  隣に `excluded: openai 21 call(s), …` が、`--summary --json`・`budget --json`・
  `--compare --json` に `excluded` が出ます。黙って落とすことはありません。
- `--backend-kind openai|all`（`report`・`sessions`・`watch`）で、それ以外の呼び出しも
  出せます。トークンは数えますが、費用は計算しません。`NON-VERTEX` の列がその件数で、
  それだけでできた行の費用は `n/a` と出ます。`budget` は Vertex の請求を見張るもの
  なので、常に Vertex の呼び出しを数えます。
- ローカルのモデルを「単価のないモデル」として警告することも、Vertex の単価を付ける
  こともありません。`google/` を外すと Vertex のモデルに一致する `google/gemma-…` の
  ような ID でも同じです。
- `--group-by runtime`・`backend`・`backend_kind` で内訳を出せます（gem-agent の
  呼び出しは backend を持たないので `(none)` と出ます）。

有料の OpenAI 互換サービスにも値段は付けません。この道具が測るのは Vertex の請求で、
外した呼び出しは画面に出ます。

**リージョン。** Vertex はリージョンのエンドポイントを global の 1.1 倍で課金します。
nagent が記録するのは main のプロファイルのリージョンだけで、セッションの見出しに
書きます。main 以外のプロファイルでの Vertex の呼び出し（main がローカルのセッションの
risk や summary の呼び出しなど）と、再開の後の呼び出しには、リージョンの記録があり
ません。これらは global として計算し、`--summary` の `location_assumed_records`
（`verify` では `LOC-ASSUMED`）として数えます。

### budget

```
$ gem-usage-lens budget --limit-usd 100
month:   2026-09-01 → 2026-10-01 (Local)   elapsed 7%
cost:    $1.60 used / $100.00 limit   2% used · $98.40 left (98%)   [normal]
         pace: on pace for $23.81 (24%) by the reset
tokens:  6.2M used (no limit set — pass --limit-usd/--limit-tokens or set [budget] in config.toml)
```

窓は `--tz` での暦月で、毎月 1 日 0:00 にリセットされます。USD と課金トークンの
両基準を表示します。ペース行は経過割合から線形に外挿し、月の先頭 5% では
1 セッションで外挿しないよう「too early」と述べます。上限は config の `[budget]`
が既定、フラグが上書きです。

### MCP サーバー

`gem-usage-lens mcp` で、蓄積した使用量をエージェントが stdio 経由で読めます
（[ADR-0003](docs/ja/adr/0003-mcp-server.ja.md)）:

```bash
claude mcp add gem-usage-lens -- gem-usage-lens mcp
```

クライアントの設定ファイルに書く場合は次のとおりです。デスクトップアプリはシェルの
`PATH` を見ないことがあるので、フルパス（`which gem-usage-lens`）で書きます:

```json
{
  "mcpServers": {
    "gem-usage-lens": { "command": "/opt/homebrew/bin/gem-usage-lens", "args": ["mcp"] }
  }
}
```

| ツール | 答えるもの |
|------|---------|
| `get_summary` | 期間の合計（既定は今日）。直前の同じ長さの期間も並べられる |
| `get_report` | 時 / 日 / 週 / 月 / セッション / プロジェクト / モデル / 呼び出し元 / ランタイム / バックエンド別の内訳を 1 ページずつ |
| `get_budget` | 今月の予算の状態と、これまでのペースでの月末の見込み |
| `get_usage` | 説明書: 引数、ページのめくり方、誤りの表（使用量そのものではない） |

- **読むだけです。** 取り込み、トランスクリプトの読み取り、ファイルの書き込み、通信は
  しません。書き込みを禁じたサンドボックスの中でも動きます。ストアを新しく保つのは
  GUI・`watch`・`daemon` の役目です。答えには必ず最後の取り込み時刻が付き、30 分を
  超えると注意書きも付きます。
- **GUI で設定した予算は見えません。** `get_budget` は `config.toml` の `[budget]` か、
  エージェントに伝えた金額を上限に使います。
- **答えの行き先。** 答えは、エージェントが使うモデルの提供者へ渡ります。答えには
  トークン数と時刻のほかに、**プロジェクトのパスとセッション ID** が入ります
  （尋ねればローカルのモデルの呼び出しの分と、付けたバックエンドの名前も）。
  プロンプトと返答はストアに無いので、答えに入ることはありません。サーバーを
  登録しなければ、何も変わりません。

## 単価

Vertex AI の **global** エンドポイントにおける USD / 100 万トークン。公式料金
ページから取り、検証日を刻んでいます（`gem-usage-lens models` が表示）。1 呼び出しの
計算:

```
(prompt − cached) × input  +  cached × input × 0.1  +  tool prompt × input  +  (output + thoughts) × output
+ $0.014（web_search の場合。Google 検索グラウンディング $14 / 1,000 クエリ。
  この呼び出しの tool prompt は無料 — 「グラウンディングが渡した入力トークンは課金しない」）
× 1.1（セッションの location が "global" 以外の場合）
```

キャッシュ入力の係数はモデルごとです。Gemini 3 系は 0.1、Gemini 4 系は 0.05 です。
Gemini Helium も ID に「4」はありませんが、料金ページの Gemini 4 の表の行なので 0.05 です
（`models` の `CACHE-READ` 列）。

入力はテキスト / 画像 / 動画の単価で計算します。Gemini 3 Flash Preview と Gemini 3.1 Flash-Lite は
音声入力に高い単価を掲載していますが、対象外です（gem-agent の利用記録は入力トークンを
モダリティ別に分けていません）。

キャッシュ保存料（明示キャッシュ）やバッチ / 優先度ティアは対象外です（gem-agent は
使いません）。キャッシュへの書き込みの料金も対象外です。料金ページは Gemini 4 Hydrogen・
Gemini Helium・Gemini 4 Neon に 2027-01-12 からの書き込み単価を掲載していますが、
gem-agent の transcript は書き込みトークン数を記録していません。

集計するのは応答が返った呼び出しだけです。gem-agent は受け取った応答から利用記録を書きます。
料金ページによると、2026-11-13 以降、Gemini 4（Gemini Helium を含む）の 32K トークンを超える出力は、リクエストが
クライアントまたはサーバーのタイムアウトで終わっても、取得可能なトークンの分が課金されます。
この課金は請求書には出ますが、本ツールには出ません。グラウンディングは「グラウンディング クエリ」単位の課金で、1 回の
プロンプトが複数クエリを発行することがあります。本ツールは `web_search` 1 回につき
1 クエリ分を加算するので、この行は下限です。Gemini 3 系・Gemini 4 系で合算される月 5,000 クエリの
無料枠も対象外です（請求額ではなく定価換算のため）。

**各呼び出しは、その時点で有効だった単価で計算します。** モデルの単価はある日付で
変わることがあります — 4 Carbon と 4 Argon は 2026-12-01 に販促価格 $2 / $10 から
$4 / $20 へ上がり、Google は 3.8 / 3.7 / 3.6 Flash を現行の導入価格 $0.75 / $3.75
から 2027-01-01 に $1.50 / $7.50 へ上げると掲載しています — そのため
単価表はモデルごとの単価を、ある瞬間から始まる期間として持ちます（`models` の
`FROM` 列）。表に載せるのは有効な単価だけです。予定された変更は実施された後に、
その日付の米国太平洋時間の午前 0 時から始まる新しい期間として追加し、`reprice` が
その瞬間以降の呼び出しだけを直します（それより前には触れません）。その更新が出荷
されるまで、価格変更後の呼び出しは旧単価で記録されます。

Flash 系の導入価格と、2026-11-30 までの 4 Carbon・4 Argon の販促価格は、料金ページ上いずれも「純支出に対する
50% のクレジット還元」で提供されます。単価表はページに載る販促価格を使うので、
Cloud Billing では定価の請求とクレジットが別の行に出て、本ツールの値は
クレジット適用後の合計に対応します。

呼び出しは gem-agent が記録したモデル ID（gem-agent の設定に書いた名前）で単価表と
照合します。Vertex が同じモデルとして受け付ける形はそのモデルに解決します: `-NNN`
スナップショットや `@<version>` の接尾辞、Google の publisher 修飾
（`google/gemini-4-argon`、`publishers/google/models/…`）。レポートの集計は記録された
ID のままです。

単価表に無いモデルは **$0** になり、それをあらゆる面で明示します: `ingest` /
`reprice` の stderr 警告、`report --summary` の `unpriced_records`（モデル別）、
GUI のバッジ。リリースを待たずに直すには `config.toml` で単価を書いて `reprice`:

```toml
[pricing.models."gemini-4-flash"]
input_per_mtok  = 1.0
output_per_mtok = 5.0
```

書いたフィールドだけが上書きされ、残りは継承します（キャッシュ倍率 0.1、
グラウンディング $0.014、非 global 1.1）。config には日付がありません: 書いた
フィールドは全日付に効くので、単価が時期で変わるモデルに `input_per_mtok` や
`output_per_mtok` を書くと、その変化は消えます — `models` と `doctor` がそれを
知らせます。キーはモデル自身の ID にしてください: `gemini-3.7-flash-001` のような
スナップショット別名は別エントリになり、組み込みモデルではなく標準の倍率と $0 の単価から始まり、
その単価変更にも追従しません — `google/gemini-4-argon` のような publisher 修飾の
キーも同じです。上書きは修飾形が解決する先の `gemini-4-argon` をキーにしてください。
解決先のモデルに単価変更がある場合、そのようなキーは書いたフィールドにかかわらず
`models` と `doctor` が名指しします。全フィールドは [config.example.toml](config.example.toml) を参照。

## 設定

`config.toml` は次の順で探します:

1. `$XDG_CONFIG_HOME/gem-usage-lens/config.toml`（変数が設定されているとき）
2. `~/.config/gem-usage-lens/config.toml`
3. `~/Library/Application Support/gem-usage-lens/config.toml`（macOS）

すべて任意。未知のキーはエラーです。セクション: `[sources] sessions_root`（gem-agent の
場所）/ `nagent_sessions_root`、`[pricing.models."<id>"]`、`[budget]`。`doctor` が読み
込んだファイルを表示します。`nagent_sessions_root` はこの版からのキーで、古い
`gem-usage-lens` は未知のキーとして止まります。同じ config を読むものはすべて更新して
ください。

store は macOS では `~/Library/Application Support/gem-usage-lens/usage.db`
（それ以外は `$XDG_DATA_HOME/gem-usage-lens`）、所有者のみ読み書き可。`ingest` は
行を削除しないので、transcript が消えても履歴は残ります。

## データソース

| 項目 | 値 |
|------|-----|
| gem-agent の sessions root | `$GEMAGENT_STATE_DIR/sessions`、無ければ `~/.local/state/gem-agent/sessions`（`--sessions-root`、`[sources] sessions_root`） |
| nagent の sessions root | `$NAGENT_STATE_DIR/sessions`、無ければ `~/.local/state/nagent/sessions`（`--nagent-sessions-root`、`[sources] nagent_sessions_root`） |
| ファイル | `**/*.jsonl`（1 セッション 1 ファイル。resume は同じファイルに追記、`/clear` は新しいファイルを開く — gem-agent ADR-0071、v0.66.0） |
| レコード | `{"kind":"usage","data":{"source","model","prompt","output","thoughts","cached","total"}}` と、ヘッダの `model` / `project` / `location`。nagent は各レコードに `purpose` / `backend` / `backend_kind` を、ヘッダに `uses` を足します |

2 つの場所を毎回読みます。存在しない場所は飛ばします。2 つの場所は重なってはなりま
せん（同じディレクトリ、または片方がもう片方の中）。重なると 1 つのファイルを二重に
数えるので、`ingest`・`watch`・`verify`・`doctor` はエラーにします。

レコードは（それぞれの sessions root からの相対）ファイルパス + バイトオフセットで
識別し、nagent のものには `nagent:` を前に付けます。そのため `ingest` を何度実行しても
二重計上せず、GUI・`watch`・daemon が同時に取り込んでも安全です。書きかけの行は次回に
回します。sessions root を変更するとそのファイルのキーが変わるので、その後は同じ
transcript を二重に取り込まず `usage.db` を削除してください。

この版より前のビルドは、1 回に 1 つの場所しか読めませんでした。nagent の場所を指して
取り込むと、nagent の呼び出しを gem-agent のものとして保存しました。`doctor` はその行を
セッション ID で見つけます。store は読み取り専用で読みます（読めないときはそう表示
します）。nagent のものとして数え直すには、`usage.db` を削除して取り込み直して
ください。

nagent の transcript には見出しの無いものがあります。取り込み時の評価（プロジェクトの
`worker/` の下）と測定の道具は、使用の行だけを書きます。そのプロジェクトは、transcript と
同じディレクトリの `.project`、`worker/` の下ならその上のディレクトリの `.project` から
取ります。前の版がこうしたファイルからプロジェクト無しで保存した行は、次の `ingest` が
名前を付けます（件数を表示します）。プロジェクトのある行は変えません。元の transcript が
消えた行はそのままです。

gem-agent v0.55（ADR-0057、2026-08-30）以前の transcript は main ループ分しか無く `source` /
`model` も無いので、ヘッダから補い `partial` として印を付けます。`verify` が一覧します。

## JSON

`report --json`、`report --summary --json`、`budget --json`、`sessions --json`、
`models --json`、`verify --json` は安定した機械可読出力です（GUI は前 3 つを使用）。
各行は `non_vertex_records` / `non_vertex_tokens`（既定の範囲では 0）を持ち、summary は
`excluded`（種類 → `{"records", "tokens"}`、外したものが無ければ `{}`）と
`location_assumed_records` を持ちます。`budget --json` と `report --compare --json` の
各期間も `excluded` を持ちます。どれも 0 のときも書きます。
`models --json` は `models`（モデル → 現在有効な単価）と `schedule`（モデル → 全
期間。各期間の `from` は開始の瞬間の RFC 3339、最初の期間は `""`）を持ちます。
時刻は秒精度の RFC 3339 です。各行に `first_record` / `last_record`（その集計単位で
最初・最後のモデル呼び出し時刻、`--tz` の地域。`--dense` の穴埋め行など時刻を持つ
レコードが無い行は `""`）が付きます。セッション行ではそれが実行時刻です — gem-agent
v0.66.0 以降のセッション ID は UUID で、開始時刻を含みません。`--sort time` は
`first_record` 順で、`--dense` とは併用できません（時系列はキー順で既に時系列です）。

## ビルド

```bash
make build      # → dist/gem-usage-lens
make test
make vet        # host + linux + windows
```

## ドキュメント

- [RFP（設計）](docs/ja/gem-usage-lens-rfp.ja.md) · [English](docs/en/gem-usage-lens-rfp.md)
- [ADR-0002 — nagent の記録を読む](docs/ja/adr/0002-read-nagent-transcripts.ja.md) · [English](docs/en/adr/0002-read-nagent-transcripts.md)、
  その[詳細設計](docs/ja/nagent-support-design.ja.md) · [English](docs/en/nagent-support-design.md)
- [ADR-0003 — MCP サーバー](docs/ja/adr/0003-mcp-server.ja.md) · [English](docs/en/adr/0003-mcp-server.md)
- [gem-agent ADR-0057 — 会計レコード](https://github.com/nlink-jp/gem-agent/blob/main/docs/ja/adr/0057-usage-accounting-records.ja.md)

## ライセンス

MIT
