# RFP: bucket-mcp

> Generated: 2026-12-15
> Status: 承認済み（2026-12-16。設計で変えた点を反映: [architecture.ja.md](architecture.ja.md) §6）。`doctor` の追加（v0.2.0）も同日承認。「v0.3.0」と書いた所は 2026-12-18 に承認

## 1. Problem Statement

エージェントのシェルをサンドボックスに入れ、`~/.aws` や `~/.config/gcloud` を読めないようにすると、
サンドボックスの中で動く aws CLI や gcloud storage も資格情報を読めず、動かなくなる。逆に読めるように
すると、エージェントはアクセストークンや鍵そのものを読み、持ち出せる。bucket-mcp は、資格情報を読む
のをサンドボックスの外で動く MCP サーバだけにし、エージェントには Amazon S3 と Google Cloud Storage
（GCS）の「バケットとオブジェクトの一覧・メタデータ・中身の読み取り」だけを渡す。エージェントが得る
のは、その資格情報で読めるオブジェクトの中身（IAM の範囲そのもの）であって、資格情報そのものではない。

利用者は nlink-jp の運用者自身。対象ランタイムは Claude Code と nagent。

## 2. Functional Specification

### Commands / API Surface

MCP サーバ（stdio）。コマンドは `bucket-mcp serve [--config <path>]`。

運用者が端末で使う確認のコマンドが `bucket-mcp doctor [--config <path>] [<URI> ...]`。`serve` と同じ config と主体で、
資格情報を得られるか、渡した URI を読めるかを確かめ、足りない権限の名前を示す。MCP のツールにはしない。

オブジェクトの場所は URI で指定する: `s3://<bucket>/<key>`、`gs://<bucket>/<key>`。
接頭辞を取るツールは `s3://<bucket>/<prefix>` を受ける。

| ツール | 内容 |
|---|---|
| `list_buckets` | 設定したプロバイダのバケット一覧（`provider` で `s3` / `gcs` を選ぶ）。件数の上限と続きのトークンを持つ |
| `list_objects` | 接頭辞・区切り文字（既定 `/`）・続きのトークン。共通接頭辞（ディレクトリ相当）とオブジェクト（キー、サイズ、更新日時、ETag/generation、ストレージクラス）を返す。v0.3.0: キーの範囲（`key_after`・`key_before`）でも絞れる |
| `list_object_versions` | 版の一覧（S3 の versionId と削除マーカー、GCS の generation と非現行版） |
| `stat_object` | 1 オブジェクトのメタデータ（サイズ、更新日時、Content-Type、Content-Encoding、ETag/generation、ストレージクラス、暗号化の種類、ユーザーメタデータ） |
| `read_object` | テキストの中身を応答で返す。`offset` と `max_bytes` で範囲を指定 |
| `download_object` | オブジェクトを work_dir 配下のファイルに保存し、パス・サイズ・sha256 を返す |
| `download_objects`（v0.3.0） | 接頭辞とキーの範囲に入るオブジェクトを、1 回の呼び出しで work_dir 配下の新しいフォルダにまとめて保存し、件数・合計サイズ・失敗・索引のパスを返す |
| `get_usage` | ツールの参照、エラーコード表、回復の手順 |

`stat_object` / `read_object` / `download_object` は任意の `version` 引数で古い版を指定できる。

### Input / Output

- **応答の上限**（いずれも config で変更可。上限に当たったら `truncated: true` と続きの位置を返し、黙って落とさない）
  - `read_object`: 既定 64 KiB、上限 1 MiB。続きは `offset` で読む。オブジェクト全体のサイズを常に返す
  - `list_buckets` / `list_objects` / `list_object_versions`: 既定 1,000 件、上限 10,000 件。続きは `continuation_token`。件数より先に、応答の大きさか要求回数で止まることがある
- **`read_object` が断るもの**（構造化エラーで `download_object` へ案内する）
  - gzip などで圧縮されたオブジェクト（`Content-Encoding` または先頭バイトで判定）。展開はしない
  - UTF-8 として読めないバイナリ
- **`download_object`**
  - 保存先は ADR-021 の work_dir 契約に従う（`work_dir` 必須・既定値なし・pathguard で判定）。場所は `<work_dir>/bucket-mcp/` に固定し、選べるのはファイル名（`filename`）だけ
  - 1 オブジェクトの上限は既定 1 GiB（config で変更可）。超えるものは取得前に断る
  - 保存先に同名のファイルがあれば断る。`overwrite: true` のときだけ置き換える
  - 書き込みは一時ファイルに書いてから名前を変える（途中で失敗しても半端なファイルを残さない）
- **キーの範囲**（v0.3.0、`list_objects` と `download_objects`）: `key_after` より後で `key_before` より前のキーだけを対象にする。ログのようにキーが日時の順に並ぶものを、期間で絞るためである。オブジェクトの更新日時では絞らない
- **`download_objects`**（v0.3.0）
  - 保存先は `<work_dir>/bucket-mcp/` の中に、呼び出しごとに新しく作るフォルダ。名前は、フォルダもファイルもサーバが決める。元のキーとの対応は索引のファイルに書く
  - 1 回の上限は既定 10,000 件・1 GiB（config で変更可）と、40 秒。上限に当たったら `truncated: true` と `continuation_token` を返し、続きは次の呼び出しで取る
  - 1 件のオブジェクトの失敗でほかを止めない。失敗の件数と、最初の 20 件のキーとコードを返し、全部は索引に書く。どのオブジェクトのせいでもない失敗（資格情報、ローカルの書き込み）と、失敗が 100 件に達したときは止め、続きから取れるようにする
  - 中身の無い「フォルダ」のオブジェクト（キーが `/` で終わる 0 バイト）は保存せず、件数だけ返す
  - 64 MiB を超えるオブジェクトは取らずに失敗として挙げ、`download_object` へ案内する
- **エラー**: mcptool の構造化エラー `{code, message, details}`。`retryable` な一過性の失敗はサーバ内で有界に再試行する
- **オブジェクトの中身は第三者のデータ**として扱い、instructions と get_usage にそう明記する
- ツールの annotations: 一覧・stat・read は `readOnlyHint: true`。`download_object`（v0.3.0 では `download_objects` も）はローカルにファイルを書くので `readOnlyHint: false`、`destructiveHint: false`（既定では上書きしない）

### Configuration

`~/.config/bucket-mcp/config.toml`（nlink-jp/toml、未知のキーは拒否）。`--config` で別のファイルを指定し、
アカウントごとに別インスタンスとして登録する（1 インスタンス = S3 の主体 1 つ + GCP の主体 1 つ）。

- `[aws]`: `profile`（`~/.aws/config` のプロファイル名）。SSO・AssumeRole・`credential_process` はそのプロファイルの定義どおりに解決する。`AWS_*` の環境変数と EC2 のメタデータは使わない。`credential_source` で元の資格情報を取る AssumeRole は動かない。`region` は任意
- `[gcp]`: ADC を使う。受け付けるのは `authorized_user` だけで、`GOOGLE_APPLICATION_CREDENTIALS` と GCE のメタデータは使わない。`impersonate_service_account`（任意）を書くと、ADC の主体からその SA の短期トークン（スコープは `devstorage.read_only`）を得て使う。`project` は `list_buckets` だけに使う。quota project は送らない（送ると、そのプロジェクトに課金される）ので、ADC に残った `quota_project_id` にも依存しない
- `[aws]` と `[gcp]` は片方だけでもよい。書いていないプロバイダの URI は構造化エラーで断る
- 上限値（`read_max_bytes` の既定と上限、一覧の件数の既定と上限、`download_max_bytes`。v0.3.0: `batch_max_objects`・`batch_max_bytes`）

config にはプロジェクト ID やプロファイル名など環境固有の値が入るので、リポジトリには例（example）だけを置く。

### External Dependencies

- Amazon S3 REST API（ListBuckets、ListObjectsV2、ListObjectVersions、HeadObject、GetObject）
- Google Cloud Storage JSON API v1（buckets.list、objects.list、objects.get）、IAM Credentials API（成り代わりのとき）
- 資格情報: `~/.aws/config` と `~/.aws/credentials`（および SSO のキャッシュ）、GCP の ADC
- Go のライブラリ: 標準ライブラリ、nlink-jp の mcptool / mcp / pathguard / toml、`golang.org/x/oauth2/google`（GCS）、S3 は aws-sdk-go-v2（config・credentials・service/s3）

## 3. Design Decisions

- **言語は Go**。組織の MCP サーバと同じく mcptool（ADR-031）と nlink-jp/mcp（ADR-030）の上に載せる。work_dir の判定は pathguard（ADR-021/022）
- **制御の置き場所**（組織ナレッジ「制御は持ち主の層に置く」）
  - 資格情報: 何を読めるかは IAM で決める。読み取り専用の主体（S3 は読み取り用ポリシーのプロファイル、GCS は読み取り専用 SA への成り代わり）を作る手順を README に書く
  - ランタイム: エージェントがツールを呼べるかはランタイムの設定。加えて、MCP の登録ファイル、bucket-mcp の実行ファイルと config、`~/.aws/`、ADC のファイルへの書き込みをサンドボックスで禁じる手順を README に書く（書けると主体や実行ファイルを差し替えられ、分離が崩れる）
  - ツール: 渡された権限の範囲で読み取りを正しく行い、量を抑え、省いた分を計上する。権限があるものを隠す仕組み（バケットの許可リストなど）は作らない
- **GCS も自前で作る**。Google 公式のリモート MCP（`storage.googleapis.com/storage/mcp`）はあるが、書き込み・削除のツールも持ち、エラーの扱いを自分で握れない。S3 と同じ契約で揃える価値を取る（利用者の判断）
- **GCS の認証は REST + `x/oauth2/google`**（bigquery-mcp と同じ構成）。ADC はマシン共有なのでスコープを狭めない。読み取り専用にするのは SA への成り代わりと IAM で行う
- **S3 の認証は SSO・AssumeRole・`credential_process` を正しく扱えることを優先**し、一次 SDK を使う（組織の是: stdlib → 一次 SDK → REST 直叩き。コミュニティ製は使わない）
- **補完する nlink-jp のツール**: bigquery-mcp（認証・エラー契約の先例）、data-toolbox-mcp（download したファイルを DuckDB/Python で分析する先）、mcp-tactics（どのサーバを使うかの案内に追加）
- **対象外**
  - 書き込み・削除・コピー・バケットの作成
  - 署名付き URL の発行（サンドボックスの外でも使える持参人の資格情報をエージェントに渡すことになり、分離の意味が消える）
  - S3 互換ストレージ（Cloudflare R2、MinIO など）
  - gzip などの展開（エージェントが download して手元で行う）
  - Requester Pays バケットの読み取り（構造化エラーで断る。エージェントの呼び出しで意図せず課金が起きないように。S3 では `access_denied` の理由の 1 つとして示す）
  - アーカイブ層のオブジェクトの復元
  - サーバ側のバケット許可リスト
  - ADC のスコープの縮小
  - サーバ側のスピル（結果をファイルに落とす仕組み）。応答の上限と計上で扱う
  - 中断した download の再開、S3 のディレクトリバケットとアクセスポイントの ARN、GCS の論理削除されたオブジェクト、結果のキャッシュ
  - v0.3.0: 更新日時や中身での絞り込み、古い版のまとめ取り、キーを並べて渡すまとめ取り、取ったファイルの結合と展開、裏で続く download（後から結果を尋ねる形）

## 4. Development Plan

### Phase 0: 前提の実測（設計の前）

Claude Code と nagent のそれぞれで、サンドボックスで `~/.aws` と `~/.config/gcloud` の読み取りを禁じたとき、
(a) シェルからの `aws s3 ls` / `gcloud storage ls` が失敗し、(b) 登録した MCP サーバのプロセスからは資格情報を
読めることを確かめる。成り立たないランタイムがあれば、この RFP の前提に戻る。あわせて、MCP の登録ファイルと
config への書き込みをサンドボックスで禁じられるかも確かめる。

### Phase 1: Design

アーキテクチャ（部品、RFP の各項目を担う部品、部品ごとの契約、対象外）、詳細設計（入力・出力・手順・上限・
エラーと敵対的な入力の扱い・テスト設計）、開発計画を `docs/{ja,en}/` に書く。設計の段で次を決める・実測する:

- S3 の依存（aws-sdk-go-v2 の依存グラフの棚卸しと、SigV4 自前実装との比較。比べるのはセキュリティと UX が先）
- Requester Pays のバケットに課金ヘッダなしで送ったときの応答（S3・GCS）と、GCS の quota project のヘッダが Requester Pays の課金として扱われないか
- 資格情報まわりの EDR から見える面の棚卸し（開くファイル、起動する子プロセス、通信先）

独立した検証パスで RFP への適合を確かめ、承認を受けてから scaffold に進む。

### Phase 2: Core

mcptool の上にサーバを組み、`list_buckets`・`list_objects`・`stat_object`・`read_object`・`get_usage` を両プロバイダで
実装する。テストは偽のサーバ（httptest）に対して行う: ページング、上限と計上、圧縮・バイナリの判定、エラーの写像、
再試行、URI の解釈。

### Phase 3: Features

`list_object_versions`、`version` 引数、`download_object`（work_dir・上書きの扱い・一時ファイル・sha256・サイズ上限）、
GCP の SA 成り代わり。AWS と GCP に試験専用のバケットと読み取り専用の主体を新しく作り、実機の E2E を行う
（版管理・gzip・バイナリ・アーカイブ層・空の接頭辞などの試験用オブジェクトを置く）。バケット名・アカウント ID・
プロジェクト ID は環境変数で渡し、リポジトリに書かない。

### Phase 4: Release

README / README.ja.md（読み取り専用の主体の作り方、サンドボックスで守るべきファイル、ランタイムごとの登録例）、
CHANGELOG、AGENTS.md。リリース手順は CONVENTIONS.md §Release Checklist。util-series への統合、org profile、
mcp-tactics の追随、knowledge への還元。

### Phase 5: doctor（v0.2.0）

設定と権限を確かめる `doctor` コマンドと、KMS の権限不足を見分けるエラー。設計は
[詳細設計 §12](design.ja.md)、段取りは[開発計画](development-plan.ja.md)。

### Phase 6: まとめて取る（v0.3.0）

`download_objects` と、キーの範囲。設計は[詳細設計 §13](design.ja.md)、段取りは[開発計画](development-plan.ja.md)。

### 独立にレビューできる単位

Phase 0 の実測結果、Phase 1 の設計文書、Phase 2（プロバイダごと）、Phase 3 の download と成り代わり。

## 5. Required API Scopes / Permissions

**AWS（読み取り専用ポリシーの例に載せる最小の集合）**

- `s3:ListAllMyBuckets`（`list_buckets`）
- `s3:ListBucket`、`s3:GetObject`
- `s3:ListBucketVersions`、`s3:GetObjectVersion`（版の一覧と、版を指定した読み取りを使うときだけ）
- SSE-KMS で暗号化されたオブジェクトを読むなら、その鍵の `kms:Decrypt`

**GCP**

- OAuth スコープ: ADC の既定（`cloud-platform`）を前提とし、狭めない。成り代わりで得るトークンは `devstorage.read_only`
- 読み取りに使う主体: `roles/storage.objectViewer`（オブジェクトの一覧と読み取り）、`list_buckets` には `storage.buckets.list` を含むロール
- SA に成り代わる場合: ADC の主体にその SA に対する `roles/iam.serviceAccountTokenCreator`

## 6. Series Placement

Series: util-series
Reason: 組織の MCP サーバ（bigquery-mcp、data-toolbox-mcp、splunk-mcp など）の置き場所。特定サービスの
対話型 CLI（cli-series）ではなく、セキュリティ調査用の lookup（cybersecurity-series）でもない。

## 7. External Platform Constraints

- S3 の ListObjectsV2 / ListObjectVersions は 1 ページ最大 1,000 件。GCS の objects.list も 1 ページの件数に上限がある。どちらも続きのトークンでたどる
- S3 の Glacier Flexible Retrieval / Deep Archive などのオブジェクトは、復元しないと GetObject できない。構造化エラーで返す（GCS の Archive クラスは即時に読めるが、取り出しに料金がかかる）
- Requester Pays のバケットは対象外。課金ヘッダを付けない場合の応答は [Phase 1 の実測](work/phase1-measurement.ja.md) にある
- GCS は、ADC に古い `quota_project_id` が残っていると、すべての呼び出しが 404 になることがある（Vertex AI は影響を受けない）。bucket-mcp は quota project を送らないので影響を受けない
- S3 のバケットはリージョンに属する。違うリージョンへの要求はリダイレクトまたはエラーになるので、バケットのリージョンを解決する
- 両クラウドのリクエスト料金（一覧・取得は件数で課金される）と通信料。上限の既定値は、エージェントの誤った呼び出しの費用を抑える役も持つ
- ADC はマシン上の全ツールが共有する 1 ファイル。スコープを狭めると gem-agent などが壊れる

---

## Discussion Log

- **動機**（2026-12-15、利用者）: エージェントが CLI でクラウドストレージを操作するには、サンドボックスが資格情報ファイルを読める状態にしなければならない。守ると CLI が動かないジレンマを、MCP に分けて解きたい
- **リスクの整理**: 誰が＝サンドボックスの中のエージェント。何を持つか＝ツールを呼ぶ権利だけ（資格情報ファイルもトークンも得ない）。新しく得るもの＝その資格情報で読めるオブジェクトの中身（IAM の範囲）
- **制御の置き場所**: cloudflare-one-mcp の中止（2026-10-25）の教訓に従い、バケットの許可リストなどツール側で封じる仕組みは作らず、IAM とランタイムで制御する。MCP の登録ファイルと config を書けると分離が崩れるので、サンドボックスで守るべきファイルとして README に書く
- **署名付き URL は作らない**: サンドボックスの外でも使える持参人の資格情報になるため
- **公式品の調査**: GCS には Google 公式のリモート MCP がある（書き込み・削除も持つ）。S3 については、一般のバケットを list/get する AWS 公式の MCP は見つからなかった（awslabs のものは S3 Tables 用）。コミュニティ製は組織の是により比較対象にしない
- **GCS も自前**（利用者の判断）: S3 と同じ契約で揃え、エラーの扱いを自分で握る
- **ツール名**: bucket-mcp（候補は object-store-mcp、cloud-storage-mcp。後者は Google の製品名と紛らわしい）
- **対象ランタイム**: Claude Code と nagent（gem-agent / lagent は外した）
- **gzip は展開しない**（利用者の判断）: 推奨案は展開だったが、展開はエージェントが download して手元で行う
- **S3 互換ストレージは対象外**: 互換品ごとの差異を検証する相手がいない
- **版の一覧も作る**（利用者の判断）: `list_object_versions` を v1 に含める
- **download は既定で上書きしない**、`overwrite` で許可。既定の上限は 1 GiB
- **GCP の資格情報は ADC ＋ SA の成り代わり**: 鍵ファイルを置かずにエージェント専用の読み取り主体を作れる。SA の鍵ファイルは受け付けない
- **SA の鍵ファイルの再検討**（2026-12-16、利用者の判断）: `gcloud` が無い環境と無人運用のために受け付ける案を検討し、扱わないと改めて決めた。Google Cloud を使うには `gcloud` でのサインインが要る
- **AWS の資格情報は config のプロファイル名**: 環境変数の鍵は読まない（起動元の環境で主体が変わらないように）
- **上限の既定値**は推奨値どおり（read 64 KiB / 1 MiB、一覧 1,000 / 10,000 件）
- **試験用バケット**は AWS と GCP の両方に新しく作る
- **Requester Pays は対象外**、構造化エラーで断る
- **`doctor` コマンド**（2026-12-16、利用者の提案）: 設計の段では作らないとしていた。公開の直後に、KMS の許可を 1 つのバケットに絞るポリシーの書き方が問題になった。起動は資格情報が無くても成功し、S3 の 403 は理由を区別しないので、設定の誤りは最初の読み取りまで分からない。その場で確かめられるように作ると改めた
- **まとめて取る `download_objects`**（2026-12-18、利用者の指摘。v0.3.0）: CloudFront のログのようにファイル数が多いものを期間で取ると、非常に時間がかかった。測ると、S3 の処理は 1 件 0.2 秒で、残りの約 30 秒は呼び出しのたびに要るモデルの生成と承認の審査だった（[実測](work/phase6-measurement.ja.md)）。呼び出しの回数を減らす以外に縮める手段が無いので、サーバの中でまとめて取る
