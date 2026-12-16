# アーキテクチャ: bucket-mcp

> Date: 2026-12-15
> Status: 承認済み（2026-12-16）。`doctor`（§3.5、§4.7、§6 の 9 と 10）も同日承認
> 上位文書: [bucket-mcp-rfp.ja.md](bucket-mcp-rfp.ja.md)
> 下位文書: [design.ja.md](design.ja.md)、[development-plan.ja.md](development-plan.ja.md)
> 実測の記録: [work/phase0-measurement.ja.md](work/phase0-measurement.ja.md)、[work/phase1-measurement.ja.md](work/phase1-measurement.ja.md)

## 1. 全体の流れ

```
エージェント（サンドボックスの中。資格情報ファイルは読めない）
   │  MCP（stdio）
   ▼
bucket-mcp serve（サンドボックスの外の 1 プロセス）
   cmd ── config を読み、サーバを組む
   tools ── 引数の検査、応答の組み立て、上限と計上
     ├─ objuri    s3:// と gs:// の解釈
     ├─ store     プロバイダ共通の型と約束、続きのトークン
     │    ├─ s3store   aws-sdk-go-v2 ── ~/.aws ──▶ Amazon S3
     │    └─ gcsstore  REST ── ADC（＋SA の成り代わり）──▶ GCS
     ├─ textpage  テキストの判定と、文字の境目での切り分け
     └─ save      work_dir への保存
```

```
運用者（自分の端末）
   │  引数と標準出力
   ▼
bucket-mcp doctor
   cmd ── serve と同じ関数で config を読み、s3store と gcsstore を作る
   doctor ── 順に確かめ、1 件ごとに 1 行を書く ── store ──▶ Amazon S3・GCS
```

## 2. 部品と、受け持つ RFP の項

| 部品 | 受け持つ RFP の項 | 中身 |
|---|---|---|
| `cmd` | §2 コマンド | `serve [--config]`、`doctor [--config] [URI ...]`、`--version` |
| `internal/config` | §2 Configuration | TOML の読み取りと検査 |
| `internal/objuri` | §2 URI での指定 | `s3://`・`gs://` の解釈と検査 |
| `internal/store` | §2 一覧・版・stat・read・download、続きのトークン | プロバイダ共通の型、`Store` の約束、トークンの封入 |
| `internal/s3store` | S3 の操作、AWS の資格情報、リージョンの解決、アーカイブ層、Requester Pays | SDK の呼び出しとエラーの写像 |
| `internal/gcsstore` | GCS の操作、ADC、SA の成り代わり、Requester Pays | REST の呼び出し、再試行、エラーの写像 |
| `internal/textpage` | `read_object` が断るもの、`offset` での続き | 圧縮・バイナリの判定、UTF-8 の境目 |
| `internal/save` | `download_object` | work_dir 契約、一時ファイル、上書きの扱い、sha256 |
| `internal/toolerr` | §2 エラー | コードの定数と一覧 |
| `internal/tools` | §2 ツール 7 本、上限、annotations、`get_usage` | ハンドラ |
| `internal/doctor` | §2 `doctor` | 確かめる順番、結果の分類、表示 |

RFP のどの項も部品を持ち、RFP に無い部品は無い。

## 3. 各部品の約束

### 3.1 `store.Store`（s3store と gcsstore が満たす）

返す事実:
- 一覧は、上流の 1 ページと次のトークン。件数の上限と計上は `tools` が行う
- `Stat` は 1 オブジェクトのメタデータと、中身を固定するための `Pin`
- `Open` は `Pin` で固定した中身の、指定した範囲の**保存されたままの**バイト列。展開しない

約束しないこと:
- 資格情報で読めるものを隠すこと。バケットの許可リストは持たない
- 上流のエラーを握りつぶして空の一覧にすること。空は、上流が空と答えたときだけ返す

### 3.2 `textpage`

バイト列を受け取り、「テキスト」「圧縮」「テキストではない」のどれかを返す。テキストなら文字の途中で切らない。
入出力を持たない純粋な関数にする。

### 3.3 `save`

判定済みの work_dir の下の `bucket-mcp/` にだけ書き、その `bucket-mcp/` 自体も判定する。中身が途中までのファイルを、
目的の名前で残さない。既定では既存のファイルを置き換えない。

### 3.4 `tools`

応答は、省いたものがあれば必ず `truncated: true` と続きの位置を持つ。続きを読んでも得られない欠け（GCS で届かなかった
バケット）は、`unreachable` に名前を挙げる。上流の文言は応答に入れず、コードと状態だけを渡す（詳細設計 §10）。

### 3.5 `doctor`

約束すること:
- `serve` と同じ config・主体・要求で確かめる。`doctor` のためだけの権限も、別の読み方も持たない
- 分かる限りのことを 1 回で示す。片方のプロバイダや 1 つの URI の失敗で、ほかの確認を止めない
- 指定したものを読めなければ失敗、使えないツールがあるだけなら注意、と分ける

約束しないこと:
- 権限が広すぎないこと。読めたかどうかしか分からない
- エージェントから起動したときに同じ結果になること。MCP の登録、サンドボックス、起動元の環境（`PATH`・プロキシ）は見ない。
  端末から流すので、`/dev/tty` を開いて入力を求める `credential_process` は、`doctor` でだけ成功しうる

## 4. 主な決定と、採らなかった案

### 4.1 S3 は aws-sdk-go-v2 の `service/s3` を使う

| 案 | セキュリティ | UX |
|---|---|---|
| **`service/s3` まで SDK**（採用） | 署名・資格情報・エンドポイントの解決を一次の実装に任せる。S3 の応答のチェックサム検証が付く（分割で上げたものなどは対象外） | SSO・AssumeRole・`credential_process`・`aws login` がプロファイルの定義どおりに動く |
| 資格情報と署名だけ SDK、S3 は REST | SDK の文書が、SDK の外での署名にはパスの符号化の注意が要ると述べている。誤れば特定のキーだけ読めない | 同じ |
| SigV4 も資格情報も自前 | SSO のトークン更新や AssumeRole を自分で書き、資格情報を扱う自前のコードが最も増える | 対応漏れのプロファイルが動かない |

依存は 18 モジュールで、すべて AWS の一次のもの（`aws-sdk-go-v2` と `smithy-go`）。`govulncheck` の検出は無かった。
資格情報と署名だけにしても 14 モジュールで、減る 4 つも一次のものである。

### 4.2 GCS には quota project のヘッダを送らない（RFP からの変更）

RFP は、config の `project` を quota project にも使うとしていた。文書と実測から、これをやめる。

- `X-Goog-User-Project` を付けると、GCS はそのプロジェクトに課金する。Requester Pays でないバケットでも同じである
  （GCS の文書）。付け続けると、他人の Requester Pays バケットの読み取り料金がこちらに請求される。RFP の
  「意図しない課金を起こさない」と両立しない
- ヘッダなしでも、利用者の ADC で自分のバケットの一覧とオブジェクトの一覧が取れた（実測）。SA の成り代わりの API も、
  ヘッダの有無で答えが変わらなかった（実測）
- ADC に残った古い `quota_project_id` が原因の 404 は、ヘッダを送らないので起きない

`project` は `list_buckets` だけに使う。`serviceusage.services.use` は要らなくなる。

### 4.3 資格情報の主体を、起動元の環境変数で変えさせない

RFP の「環境変数の鍵は読まない」を、主体を変えうる入口すべてに広げる。

- **AWS**: 起動時に、自プロセスの環境から `AWS_` で始まる変数をすべて消す。鍵だけでなく、`AWS_CONFIG_FILE` や
  `AWS_ENDPOINT_URL` も主体や送信先を変えるためである。EC2 のメタデータへの問い合わせも止める。
  その結果、プロファイルが `credential_source`（`Environment`・`EcsContainer`・`Ec2InstanceMetadata`）で元の資格情報を
  取る AssumeRole は動かない。`source_profile` の AssumeRole、SSO、`credential_process` は動く
- **GCP**: ADC は決まった場所のファイルだけを読む。`GOOGLE_APPLICATION_CREDENTIALS` は読まず、GCE のメタデータにも
  問い合わせない。受け付ける型は `authorized_user` だけにする。SA の鍵ファイルは RFP どおり断る

採らなかった案は、`google.DefaultTokenSource` をそのまま使うこと。環境変数が最優先なので、SA の鍵ファイルが使われうる。

### 4.4 保存先は `<work_dir>/bucket-mcp/` に固定し、名前だけを選ばせる

bucket-mcp はサンドボックスの外で動く。任意の相対パスに書けると、サンドボックスが守る `.mcp.json`、
`.claude/settings.json`、`.git/hooks` などを、第三者が置いたオブジェクトの中身で作れてしまう。

- 誰が: 中身を第三者に誘導されたエージェント。何を持つか: `download_object` を呼ぶ権利。新しく得るもの: サンドボックスの
  外で動くプログラムの登録
- サーバの名前の付いたディレクトリに固定すれば、プロジェクトの直下や `.claude/` の直下の決まった名前には届かない。
  ADR-021 §5 が求める「書いたサーバが分かること」も満たす

**残る危険**: `work_dir` に `<プロジェクト>/.claude/skills` のような場所を渡すと、`bucket-mcp/SKILL.md` は作れる。
work_dir の判定（pathguard）は、プロジェクトの中の `.claude` を拒まない。work_dir に書くほかのサーバにも共通する
性質なので、このサーバだけの規則は足さない。`download_object` の呼び出しを確認なしで許すかは、ランタイムの設定で決める
（README に書く）。

### 4.5 `read_object` は、先に `Stat` してから範囲を取る

1 回の GET で済ませる案もあるが、採らない。GCS は中身を取る要求（`alt=media`）のエラーを JSON でなく HTML で返し、
理由のコードを持たない（実測）。先に `Stat` すれば、理由の分かるエラーを返せ、同じ中身に固定して読める。代償は要求 1 回分。

### 4.6 一覧のトークンは、問い合わせに結び付ける

上流のトークンをそのまま渡すと、別の接頭辞の続きとして使われたときに、黙って違う一覧を返しうる。ツール名・URI・区切り文字の
指紋を一緒に封入し、違えば送る前に断る。

### 4.7 設定の確認は、本物の要求で行う運用者のコマンドにする

| 案 | 採らない理由 |
|---|---|
| `serve` の起動時に確かめる | セッションのたびに資格情報を取りに行き、`credential_process` が動く。サインインが切れているだけで、サーバごと使えなくなる |
| MCP のツールにする | 直せるのは運用者で、エージェントではない。エージェントには、各ツールのエラーが足りない権限を伝える |
| IAM のシミュレーションで調べる | `iam:SimulatePrincipalPolicy` など、読み取りに要らない権限を主体に足すことになる |
| 最初の失敗で止める（bigquery-mcp の `doctor`） | 主体が 2 つあり、URI ごとに結果も違う。止めると、直しては流すのを繰り返すことになる |

**KMS の見分けは `s3store` と `gcsstore` に置く。** S3 の HeadObject に要る権限は GetObject と同じ `s3:GetObject` で、`kms:Decrypt` が要るのは
チェックサムを求めたときだけである（S3 の API の文書）。このサーバは HeadObject でチェックサムを求めない。だから、`Stat` が通り、
暗号化が KMS で、`Open` だけが `AccessDenied` なら、まず間違いなく `kms:Decrypt` がその要求に許されていない。`read_object` と `download_object` も `Stat` の後に `Open`
するので、`doctor` だけの判断にせず、どの経路のエラーでも同じ名前を返す。文書は「KMS の権限が無くても HEAD は通る」と直接は
書いていないので、実装の前に実物で測る（§7）。

GCS の顧客管理の鍵（CMEK）は、読む側でなく Cloud Storage のサービスエージェントが復号する。鍵が使えなくても、メタデータはほぼ
読める（どちらも GCS の文書）。`Stat` と `Open` に要る主体の権限は同じ `storage.objects.get` なので、`Stat` の後に CMEK の中身だけが
403 なら、主体の権限の不足と示すのは誤りである。サービスエージェントが鍵を使えないことを疑うように示す。鍵を使えないときの実物の
応答は測っていない（Google Cloud のキーリングは消せずに残るため）。403 でなければ `upstream_error` のままになる。
CRC32C も CMEK で暗号化される（GCS の文書）。`Stat` は CRC32C も求めるので、鍵が使えないと `Stat` 自体が拒まれるかもしれない。
そのときは、従来どおり `storage.objects.get` の不足と示してしまう。

## 5. 外から見える振る舞い（EDR から見える面）

`doctor` も、読むファイル・子プロセス・通信先は `serve` と同じで、work_dir には書かない。

| 種類 | 内容 |
|---|---|
| 読むファイル | config、`~/.aws/config`、`~/.aws/credentials`、`~/.aws/sso/cache/`、`~/.aws/login/cache/`、`~/.config/gcloud/application_default_credentials.json`（Windows は `%APPDATA%\gcloud\`） |
| 書くファイル | `<work_dir>/bucket-mcp/`。SSO と `aws login` のトークンを更新したときは、SDK がそのキャッシュを書き直す（aws CLI と同じ） |
| 起動する子プロセス | プロファイルに `credential_process` があるときだけ、そのコマンド（SDK が起動する） |
| 通信先（HTTPS） | `*.amazonaws.com`（S3・STS・SSO・OIDC・サインイン）、`storage.googleapis.com`、`oauth2.googleapis.com`、`iamcredentials.googleapis.com`（成り代わりのときだけ）。`HTTPS_PROXY` があればプロキシ経由。プロファイルに `endpoint_url` があれば、その宛先へ送る。`http://` と書いてあれば暗号化されない。`credential_process` のコマンドの通信先は、そのコマンドによる |
| しないこと | 待ち受け、テレメトリ、メタデータサーバへの問い合わせ、資格情報のディスクへの保存（SDK のキャッシュ更新を除く） |

次のものを書き換えられると、主体を差し替えられるか、サンドボックスの外でコマンドを起動される。サンドボックスからの
書き込みを禁じるよう、README に書く。

- MCP の登録ファイル
- bucket-mcp の実行ファイルと config
- `~/.aws/` のディレクトリごと。`credential_process` は `config` だけでなく `credentials` に書いても動く（実測）
- ADC のファイル

## 6. RFP からの変更（承認済み。RFP に反映した）

| # | 変更 | 理由 |
|---|---|---|
| 1 | GCS に quota project のヘッダを送らない。`project` は `list_buckets` だけに使う | §4.2 |
| 2 | `AWS_*` と `GOOGLE_APPLICATION_CREDENTIALS` をすべて無視し、ADC は `authorized_user` だけを受ける。EC2・GCE のメタデータも使わない。`credential_source` を使う AssumeRole のプロファイルは動かない | §4.3 |
| 3 | `list_buckets` にも `max_entries` と `continuation_token` を付ける | 上限と計上を、ほかの一覧と揃える |
| 4 | `download_object` の保存先を `<work_dir>/bucket-mcp/<filename>` に固定する | §4.4 |
| 5 | S3 の Requester Pays は、専用のコードでなく `access_denied` で返し、考えられる理由の 1 つとして挙げる | S3 の文書では 403 AccessDenied で、ほかの権限不足と区別できない。認証済みの応答も同じだった（§7） |
| 6 | 成り代わりで得るトークンのスコープは `devstorage.read_only` にする。RFP の「スコープを狭めない」は ADC のもので、こちらは変えない | この API はスコープの指定が必須で、読み取りにはこれで足りる |
| 7 | 一覧は、`max_entries` の前に大きさ（4 MiB）か要求回数で止まることがある | 応答を MCP の 1 行の上限に収める |
| 8 | 対象外を足す（§8） | 下の一覧のとおり |
| 9 | `doctor` コマンドを作る（v0.2.0） | §4.7 |
| 10 | KMS の鍵で暗号化された S3 のオブジェクトで、`Stat` の後の中身だけが `AccessDenied` なら、`required_permission` を `kms:Decrypt` にする。GCS の CMEK では、サービスエージェントの鍵の権限を疑うと示す（v0.2.0） | §4.7 |

## 7. 実装の後に測った事項

設計の時点では測れていなかった。どちらも、設計を変える結果ではなかった。

- **S3 の Requester Pays に、認証済みで課金ヘッダなしに送ったときの本文**: 403 `AccessDenied` で、文言は
  「Access Denied」だけ。ほかの権限不足と見分けられないので、専用のコードは作らない（[実測](work/phase1-measurement.ja.md)）
- **版・gzip・アーカイブ層・KMS の実物の応答**: 試験用バケットで確かめた（[記録](work/phase3-check.ja.md)）

**まだ測っていないもの**: `s3:GetObject` はあるが `kms:Decrypt` の無い主体への、HeadObject と GetObject の応答。§4.7 の見分けは、
HeadObject が 200、GetObject が 403 `AccessDenied` になることに拠る。あわせて、GCS で `storage.objects.list` の無い主体が、無い
オブジェクトを指したときの応答（403 なら、S3 と同じ注意が文言に要る）。どちらも実装の前に測る。
前者が違えば、設計を直して承認を得る。後者の結果による文言は詳細設計 §10.2 に決めてある（開発計画 Phase 5）。

## 8. 対象外

RFP §3 の対象外のほか、次も作らない: 中断した download の再開、S3 のディレクトリバケット
（`--x-s3`）、名前が `--xa-s3`・`--op-s3` で終わるもの、アクセスポイントの ARN、GCS の論理削除されたオブジェクト、結果のキャッシュ。

`doctor` では、次を作らない: 設定の修正、書き込みが拒まれることの確認、主体の名前の表示、MCP の登録とサンドボックスの設定の検査。
