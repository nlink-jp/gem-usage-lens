# ADR-0002: nagent の記録を読む — 2 つのランタイムの Vertex 費用を 1 つの集計にする

| 項目 | 値 |
|-------|-------|
| Status | Accepted |
| Date | 2026-11-30 |
| Binds | gem-usage-lens |
| Decision makers | nlink-jp maintainers |
| Triggered by | gem-agent と lagent を統合した nagent がリリースされた（v0.1.x）。nagent の RFP §4「依存」は、gem-usage-lens が nagent の transcript と使用記録を読めるようにすることを、このリポの仕事として挙げている |

## 背景

### nagent の記録

nagent は transcript の形式を gem-agent のものを土台にしている（nagent RFP §2、
design §6.3）。置き場所と、増えた項目は次のとおり。

- **場所**：`$NAGENT_STATE_DIR/sessions`。変数が無ければ `~/.local/state/nagent/sessions`。
  下の並びは gem-agent と同じで、`projects/<エスケープしたパス>/<UUID>.jsonl` になる。
- **見出し（kind=`session`）**：`schema` は gem-agent と同じ 2 なので、見出しの
  `schema` ではランタイムを見分けられない。`uses` が増えた。これは用途
  （main・risk・summary・librarian）ごとの割り当てで、`purpose`・`backend`
  （プロファイルの名前）・`backend_kind`（`vertex` か `openai`）・`model` を持つ。
  `location` は **main のプロファイルのもの**である（nagent `cmd/startup.go:354`、
  `/clear` は `cmd/live.go:468`）。main が kind=openai なら空になる。
- **再開では見出しを書き直さない**：再開は同じファイルに追記し、`resumed` の記録
  （版だけを持つ）を書く（nagent `internal/session/session.go:328-370`、
  `cmd/sessions.go:165-176`）。main の location は `GOOGLE_CLOUD_LOCATION`・
  `NAGENT_LOCATION` で起動ごとに変えられる（nagent `internal/config/config.go:868-873`）
  ので、再開の後の呼び出しは、見出しと違うリージョンで課金されていることがある。
- **使用記録（kind=`usage`）**：gem-agent の項目に、`purpose`・`backend`・`backend_kind`
  が増えた。nagent の使用記録を書く 12 の経路はすべて用途を名乗る。ロガーはその用途の
  プロファイルを埋める（`session.go:399-405`）ので、記録が自分の `backend_kind` を持つ。
- **transcript は写さない**：`nagent import` は transcript と使用記録を写さない
  （nagent design §4.1）。同じ呼び出しが 2 つの場所に現れることはない。

### いまの gem-usage-lens を nagent の記録に当てた実測

作者の nagent の記録を、手元にあった v0.2.4 の後の開発版のビルドに `--sessions-root`
で読ませた（v0.2.4 と v0.2.5 の違いは単価表だけで、解析・集計の部分は同じ）。集計 DB
は作業用の場所に分け、作者の DB には触れていない。件数は 2026-11-30 の時点で、ファイル 15 件・
使用記録 42 件（kind=vertex 21 件、kind=openai 21 件）である。

- **解析は直さずに通る。** `verify` の CHECKSUM-NG は 0 件だった。
- **既定では見つからず、1 回に読める場所は 1 つだけ。** 既定の場所は gem-agent の
  ものだけである。gem-agent と nagent の両方を使っている間は、Vertex の請求は
  1 本なのに、両方を 1 つの集計に入れる手段がない。
- **ローカルのモデルが「単価のないモデル」として警告される。** kind=openai の
  `thinkingmachines/inkling-2-mini` と `google/gemma-4-26b-a4b` が未価格として
  数えられ、GUI の警告の印が消えなくなる。しかも単価の検索は Google の publisher 修飾
  （`google/`）を剥がす（`core/pricing/table.go:215-235`）。そのため、いつか Vertex の
  表に `gemma-4-26b-a4b` が載ると、手元で動かした呼び出しに Vertex の単価が黙って付く。
- **多くの Vertex の呼び出しで、リージョンが記録から分からない。** kind=vertex の
  21 件のうち、記録の backend が main の backend と同じで、見出しの `location` が
  当てはまるのは 8 件だけだった。残りの 13 件は main が kind=openai のセッションの
  risk・summary の呼び出しで、リージョンを記録のどこからも読めない。lens はこれを
  global として計算する。main と risk が別のリージョンの Vertex プロファイルを使う
  とき、または再開の後で main のリージョンが変わったときも、見出しのリージョンが
  黙って当たる。global 以外のリージョンは 1.1 倍なので、どれも金額がずれる。
- **ランタイム・バックエンドごとの内訳が出せない。**

## 決定

1. **読む場所を名前つきで 2 つ持つ。** `gem-agent` と `nagent` の 2 つで、どちらも
   毎回読む。
   - 既定はそれぞれのランタイム自身の規則に従う。gem-agent は `$GEMAGENT_STATE_DIR/sessions`、
     無ければ `~/.local/state/gem-agent/sessions`。nagent は `$NAGENT_STATE_DIR/sessions`、
     無ければ `~/.local/state/nagent/sessions`。
   - 上書きは、config の `[sources]` の `sessions_root`（いまのまま gem-agent の場所）に
     `nagent_sessions_root` を足し、フラグは `--sessions-root` に `--nagent-sessions-root`
     を足す。
   - 場所が無いのはエラーにしない。どちらか一方しか使っていないマシンでも、そのまま
     動く。`verify` も、2 つの場所の両方に transcript が無いときだけエラーにする
     （いまは 0 件でエラーになる。`cmd/commands.go:786-788`）。
   - **2 つの場所が重なってはならない。** 両方の場所のシンボリックリンクを解いて
     比べ、同じか、片方がもう片方の中にあれば、`ingest` と `doctor` はエラーにする。
     重なっていると、同じファイルを 2 つの鍵で二重に数えるからである。
   - `doctor` は 2 つの場所と、それぞれがどこから決まったか（既定・環境変数・config・
     フラグ）を出す。

2. **鍵は gem-agent の分を変えず、nagent の分にだけ前置きを付ける。**
   - nagent の記録の鍵は `nagent:<相対パス>@<バイト位置>` にする。
   - gem-agent の場所の下で、相対パスが `nagent:` で始まるファイルは読まずに数え、
     `verify` と `doctor` に出す。gem-agent はそのような名前を作らないが、`Discover` は
     場所の下の `*.jsonl` を何でも拾うので、衝突しないことを構造で守る。
   - いまの `usage.db` は作り直さずにそのまま使える。`ingest_state` は絶対パスを鍵に
     しているので、変えなくてよい。

3. **store に列を 4 つ足す。** `addedColumns` で次の列を足す。
   - `runtime`：`gem-agent` か `nagent`。
   - `backend`：プロファイルの名前。
   - `backend_kind`：決定 4 で決めた種類。`vertex`・`openai` などのほか、決められ
     なかったものは `unknown` として保存する。
   - `location_assumed`：決定 6 でリージョンを仮定したら 1。

   前からある行は NULL のままにして、読むときに `COALESCE` で `gem-agent`・`""`・
   `vertex`・0 として扱う。作者の DB の行は、どれも gem-agent の場所から入れたもの
   なので、この読み方で正しい。ただし v0.2.5 までの版でも、`--sessions-root` や
   config で nagent の場所を指せば、nagent の記録を gem-agent の記録として入れられた。
   そうして入った行は `ingest_state` が末尾まで進んでいるので、新しい版でも読み直さ
   れない。`doctor` は、`runtime` が gem-agent の行（NULL を含む）のうち、セッション
   ID が nagent の場所にある transcript のファイル名（UUID）と一致するものを数え、
   1 件以上あれば知らせる。セッション ID は UUID なので、2 つのランタイムの間で偶然に
   一致することはない。新しい版が nagent の記録を取り込み続けても、この知らせは
   消えない（2026-11-30 改訂。下の「改訂」を参照）。

4. **値段を付けるのは Vertex の呼び出しだけにする。** 記録ごとに `backend_kind` を
   次の順に決める。
   1. 使用記録の `backend_kind`
   2. 見出しの `uses` のうち、記録の `purpose` に当たるものの `backend_kind`
   3. gem-agent の場所の記録なら `vertex`
   4. どれにも当たらなければ `unknown`

   扱いは種類ごとに次のとおり。
   - `vertex`：いまのとおり単価表で計算する。publisher 修飾を剥がすのもこの場合だけ。
   - `vertex` と `unknown` 以外（`openai` と、これから増える種類すべて）：値段を
     付けない。`cost_usd` は 0 で保存するが、「単価のないモデル」には数えない。
     `ingest`・`reprice` の警告、GUI の印、`unpriced_*` のどれにも出さない。
   - `unknown`：Vertex として扱う。単価表がそのモデルを知っていれば計算し、知らな
     ければいまのとおり未価格として警告する。月予算の監視では、多く数えるほうが
     少なく数えるより安全だからである。`verify` の KIND-UNKNOWN の列で数える。
     nagent のいまの書き方では、`unknown` は起きない。

5. **既定の集計は Vertex の呼び出しだけにし、外したものは必ず数えて出す。**
   - **範囲**：`report`・`sessions`・`budget`・`watch`・`--summary`・`report --compare`
     は、既定で `COALESCE(backend_kind,'vertex') IN ('vertex','unknown')` の行だけを
     数える。予算の両方の基準（USD と課金トークン）もこの範囲で数える。
   - **範囲の切り替え**：`--backend-kind vertex|openai|all` で範囲を変えられる。既定は
     `vertex` で、これは `vertex` と `unknown` を指す。
   - **集約した行**：行の `cost_usd` は、その行に含まれる Vertex の分だけの合計である。
     JSON の行には `non_vertex_records` と `non_vertex_tokens` を常に書く（既定の範囲
     では 0）。表は、範囲に Vertex 以外が入るときだけ NON-VERTEX の列を出す。
     Vertex 以外だけでできた行の金額は、表では `n/a` と出す。
   - **外した分**：Summary の JSON に `excluded` を足す。範囲から外した記録を種類
     ごとに `{"openai": {"records": N, "tokens": X}}` の形で入れ、無いときは `{}` を
     書く。省略はしない。表の出力にも、空でなければ 1 行で出す。
   - **内訳**：`--group-by` に `runtime`・`backend`・`backend_kind` を足す。前からある
     gem-agent の行は、`backend` が空なので `(none)` として出す。

6. **リージョンは記録ごとに決め、決められなかったものを数える。** 記録ごとに次の順で
   決め、決めた値を `location` の列に、仮定したかどうかを `location_assumed` の列に
   保存する。
   1. 使用記録の `location`。いまの nagent は書いていない。下の issue を参照。
   2. 次の 3 つがすべて成り立つとき、見出しの `location`。見出しの `location` は
      main のプロファイルのものだからである。
      - 記録の `backend` が空でない。
      - それが見出しの `uses` の main の `backend` と同じ。
      - 記録がそのファイルの最初の `resumed` の記録より前にある。
   3. gem-agent の記録なら、いまのとおり見出しの `location`。
   4. どれにも当たらなければ `global` で計算し、`location_assumed` を 1 にする。

   `verify` に、リージョンを仮定した記録（LOC-ASSUMED）の列を足す。Summary の JSON
   には `location_assumed_records` を足し、0 のときも書く。

   nagent には、使用記録そのものに `location` を足してもらうよう issue で提案する。
   ロガーが `backend` と同じように埋められ、用途ごとにも、再開の後にも正しくなる。
   文面は作者が確かめてから出す（ADR-025）。これは nagent の判断であって、この ADR の
   段ではない。それまでは 2 と 4 で動き、仮定した件数が画面に出る。

7. **GUI に渡す契約は JSON のキーだけにする。** GUI（gem-usage-lens-gui）は別の
   リポで、この ADR は GUI を縛らない。この ADR が決めるのは、GUI が読む JSON の
   契約である。
   - Summary に `excluded`（決定 5 の形）と `location_assumed_records`（整数）を足す。
     どちらも常に書く。
   - Row に `non_vertex_records`・`non_vertex_tokens` を足す。常に書く。
   - いまあるキーの名前・型・意味は変えない。`cost_usd` と課金トークンが Vertex の
     範囲になるのは、今日の gem-agent の行では今までと同じ値である。

   GUI は未知のキーを無視するので、古い GUI に新しい CLI を同梱しても壊れない。
   これらをどう表示するか（どの期間の Summary を、どんな言葉で出すか）は GUI のリポで
   決める。GUI は同梱の CLI で毎分 ingest するので、CLI を出したら同梱の更新が要る
   ことも、GUI のリポに issue で伝える。

8. **名前は変えない。** この道具が測るのは Vertex の Gemini の費用で、それは nagent に
   なっても変わらない。名前を変えると、tap の formula と cask、bundle ID、DB の
   置き場所まで変わるが、それで得るものがない。説明の文は変える。ヘルプの 1 行目、
   README / README.ja、CLAUDE.md・AGENTS.md の概要、`config.example.toml` が対象で、
   「gem-agent と nagent の記録から」と書く。

9. **`librarian` を呼び出し元の定数に足す。** gem-agent ADR-0083 から gem-agent も
   書いている呼び出し元だが、`core/model/types.go:13-22` の定数に無い。文字列は
   そのまま通るので集計は正しいが、定数の一覧が実際に書かれる値と食い違っている。

## 結果

- 作者の `usage.db` は作り直さずに使い続けられる。gem-agent の記録の鍵・金額・
  リージョンは変わらない（テストで固定する）。
- 月予算は、gem-agent と nagent の Vertex の呼び出しを 1 本で数える。Vertex の請求と
  同じ範囲になる。
- **注意：config に `nagent_sessions_root` を書くと、古い CLI は未知のキーで止まる。**
  config の厳格な読み込みは意図した作りなので変えない。CHANGELOG と README で
  知らせる。
- 要るテスト：
  - 2 つの場所を読み、それぞれの鍵の形になること。gem-agent の場所の下の
    `nagent:` で始まるファイルが、読まずに数えられること。
  - 2 つの場所が同じ・入れ子・シンボリックリンクで同じときに、`ingest` と `doctor`
    がエラーになること。片方だけが空のときの `verify`。
  - 前からある行が `gem-agent`・`vertex` として読まれ、金額が変わらないこと。
    nagent の記録を gem-agent の行として入れた DB を、`doctor` が見つけること。
  - 決定 4 の順の各段：使用記録・見出しの `uses`・gem-agent の場所・`unknown`。
  - kind=openai の記録が、`ingest` と `reprice` の未価格の警告にも `unpriced_*` にも
    数えられず、publisher 修飾が剥がされないこと。`google/gemma-…` を Vertex の表に
    載せた合成の表で確かめる。
  - 既定の範囲と `--backend-kind` の 3 つの値。`report --compare` と `budget` が範囲に
    従うこと。`excluded` が空のときも `{}` で書かれること。
  - 集約した行で、Vertex と Vertex 以外が混ざるときの `cost_usd` と `non_vertex_*`。
    `--group-by backend` で、gem-agent の行が `(none)` になること。
  - 決定 6 の順の各段。`backend` が空の記録が段 2 に当たらないこと。`resumed` の後の
    記録が段 2 に当たらないこと。使用記録に `location` がある場合も、合成の記録で
    確かめる。
  - `reprice` が Vertex 以外の行を 0 のまま残し、保存した `location` と
    `location_assumed` を使うこと。
- **許容：これから増える種類が有料でも、既定では金額に入らない。** kind=openai の
  先が有料の OpenAI 互換サービスでも、この道具はその単価を知らない。Vertex の費用を
  測る道具なので、その分は外す。そのかわり、外した件数とトークン数を必ず出す
  （決定 5）ので、黙って少なく数えることにはならない。
- **許容：nagent が使用記録に `location` を書くまで、多くの呼び出しのリージョンが
  仮定になる。** 2026-11-30 の作者の記録では、Vertex の呼び出しの 62%（21 件中 13 件）
  が仮定に当たった。端の例ではなく多数派なので、issue は早めに出す。ずれは
  non-global の 1.1 倍の分だけで、その件数は画面に出る。
- lagent の transcript は読まない。lagent はローカルの LLM だけを呼ぶので、Vertex の
  費用が無い。
- gem-agent が使われなくなっても、その場所は読み続ける。過去の分の集計と reprice に
  要るからである。

## 検討した代替案

- **A. nagent 用の lens を新しく作る。** 単価表が 2 つになり、値段が変わるたびに
  2 か所を同じように直すことになる。手で写すときの漏れは、nagent を作った理由
  そのものである。月予算も 2 つに割れる。
- **B. nagent に金額の表示を組み込む。** gem-agent ADR-0057 は、単価表と費用の
  レポートを意図してランタイムの外に置いた。nagent もそれを引き継いでいて、
  マニュアルは金額をこの道具に案内している。値段が変わるたびに nagent の
  リリースが要ることにもなる。
- **C. nagent のテレメトリのローカルのログを読む。** 混んだときや 1 日の上限に
  達したときに記録を落とし、`retain_days`（既定 30 日。nagent design §6.1）より古い
  ファイルを消す作りである（§6.2）。費用の集計の元にはできない。費用の正しい記録は
  transcript である。
- **D. 鍵を全部付け直す（gem-agent の分にも前置きを付ける）。** 形は揃うが、
  得るものがない。
- **E. ローカルのモデルの呼び出しを $0 として合計に入れる。** トークンの合計と
  課金トークンの予算に、課金されないトークンが混ざる。$0 は「無料だった」と
  読まれるが、有料の OpenAI 互換サービスなら誤りになる。
- **F. いまのまま、未価格として出す。** 警告の印が消えなくなり、本当に単価の無い
  Vertex のモデルが出てきても気づけない。
- **G. nagent の場所だけを読むように切り替える。** 11 月のように両方を使った月の
  予算が欠け、過去の分の reprice もできなくなる。
- **H. nagent への提案を「見出しの `uses` に `location`」にする。** 見出しは再開で
  書き直されないので、起動ごとにリージョンを変えた再開の後の呼び出しには、やはり
  古い値が当たる。使用記録そのものに書くほうが、どの場合にも正しい。

## 改訂

- **2026-11-30（承認の当日）**：決定 3 の取り込み違いの検出を、「nagent の場所に
  `ingest_state` があり、`nagent:` の行が 1 つも無い」から、セッション ID の照合に
  改めた。設計書の独立検証の指摘による。前の条件では、新しい版が nagent の記録を一度
  でも取り込むと後の条件が偽になり、取り違えた行が残ったまま知らせが消える（GUI は
  毎分取り込むので、ほぼすぐに消える）。また、使用記録の無い nagent のファイルしか
  無いときは、取り違えが無くても知らせていた。作者の判断。
- **同日**：決定 1 の行番号の引用を、いまのコードに合わせて直した
  （`cmd/commands.go:786-788`）。

## 参考

- nagent RFP §2・§4、design §4.1・§6.1・§6.2・§6.3（`lab-series/nagent/docs/ja/`）
- nagent `internal/session/session.go`（`Header`・`UseRef`・`UsageRecord`・再開）、
  `cmd/startup.go:354`・`cmd/live.go:468`（見出しの `location` は main のプロファイルの
  もの）、`cmd/sessions.go:165-176`（再開）、`internal/config/config.go:868-873`
  （リージョンの環境変数）
- gem-agent ADR-0057（使用記録）・ADR-0022（状態ディレクトリ）・ADR-0083（librarian）
- 本リポ ADR-0001（適用開始日つき単価。`reprice` はレコード自身の時刻で引く）
