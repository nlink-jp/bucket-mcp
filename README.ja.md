# bucket-mcp

Amazon S3 と Google Cloud Storage を読み取る MCP サーバ。エージェントのサンドボックスで
クラウドの資格情報ファイルを閉じたまま、オブジェクトの一覧と読み取りをできるようにする。
資格情報を開くのは、サンドボックスの外で動くこのサーバだけである。

[English](README.md)

## ツール

| ツール | 内容 |
|---|---|
| `list_buckets` | 設定した AWS アカウントか Google Cloud プロジェクトのバケット |
| `list_objects` | 接頭辞の下のオブジェクト。1 階層ずつか、すべてか、キーの範囲に入るものだけ |
| `list_object_versions` | 接頭辞の下のすべての版。削除されたものも含む |
| `stat_object` | 1 オブジェクトのメタデータ |
| `read_object` | オブジェクトの UTF-8 テキスト。1 ページずつ |
| `download_object` | 1 オブジェクトを、そのまま `<work_dir>/bucket-mcp/` に保存する |
| `download_objects` | 多数のオブジェクトを 1 回の呼び出しで、そこに作る新しいフォルダへ保存する（[使い方](#多数のオブジェクトをまとめて取る)） |
| `get_usage` | 使い方の全体とエラーの表 |

オブジェクトは `s3://bucket/key` と `gs://bucket/key` で指す。キーはエスケープせず、
書いたとおりに扱う。`stat_object`・`read_object`・`download_object` には `version` を渡せる。
`read_object` は圧縮されたオブジェクトとバイナリを断るので、それらは download する。
S3 の Glacier Flexible Retrieval と Deep Archive のオブジェクトは、先に復元が要る
（このサーバは復元しない）。Requester Pays のバケットは断る。自分のバケットを読むときは、
提供元が定める要求・転送・取り出しの料金がかかる。

書き込み・削除・署名付き URL を作るツールは無い。読んでよいバケットの一覧も持たない。
何を読めるかは、設定した主体の権限で決まる。

## 多数のオブジェクトをまとめて取る

エージェントにとっては、ダウンロードそのものより、呼び出し 1 回にかかる時間の方がはるかに長い。
ローカルのモデルと自動承認の組で測ると 1 回に約 30 秒で、S3 の分はそのうち 0.2 秒だった。
だから、期間を決めてログを取るときは、ファイルごとに呼ばず 1 回で取る。

```json
{
  "uri": "s3://example-logs/E1ABC.",
  "key_after": "E1ABC.2026-12-16",
  "key_before": "E1ABC.2026-12-18",
  "work_dir": "/path/to/your/session"
}
```

これで CloudFront のログが 2 日分取れる。両端はキーか、キーの途中までの文字列で、どちらもそれ自身を
含まない。比べるのは名前だけなので、キーに年から順に時刻が書かれているものに使える。

- 保存先は `bucket-mcp/batch-<時刻>-<乱数>/` で、ファイル名はキーの順に `000001-<キーの末尾>`。
  名前はサーバが決める。キーの名前はバケットに書き込む人が選べるもので、`CLAUDE.md` という名前の
  ファイルを指示として読むエージェントがあるためである
- 隣の `batch-….jsonl` に、1 件 1 行で、ファイル・キー・大きさ・時刻・SHA-256 か、失敗の理由がある
- 1 回に取るのは 10,000 件・1 GiB（`batch_max_objects`・`batch_max_bytes`）・約 40 秒までで、
  残りがあれば続きの取り方を返す
- 1 件の失敗では、ほかは止まらない。64 MiB を超えるものは失敗として挙がるので、`download_object` で取る

## インストール

```bash
brew install nlink-jp/tap/bucket-mcp
```

またはリリースのページから、環境に合うアーカイブを取って展開する。ソースからは
`make build`（→ `dist/bucket-mcp`）。

実行ファイルは、エージェントのサンドボックスが書き込めない場所に置く。理由は
[サンドボックスから書き込ませないもの](#サンドボックスから書き込ませないもの)にある。

## 設定

[config.example.toml](config.example.toml) を `~/.config/bucket-mcp/config.toml` に写す。
書くのは AWS のプロファイル名と Google Cloud のプロジェクト（どちらか一方でもよい）で、
資格情報は書かない。

```toml
[aws]
profile = "example-readonly"

[gcp]
project = "example-project"
```

サーバは `aws` も `gcloud` も呼ばず、資格情報のファイルを直接読む。CLI が要るのは、サインインのときだけである。

- **AWS の SSO**: `aws sso login --profile <サインインするプロファイル>`
- **AWS のアクセスキー**: `aws` は要らない。`~/.aws/credentials` に次のように書く（`chmod 600` にする）

  ```ini
  [example-readonly]
  aws_access_key_id = <アクセスキー ID>
  aws_secret_access_key = <シークレットアクセスキー>
  ```

- **Google Cloud**: `gcloud auth application-default login`。このファイル（ADC）を作るのに `gcloud` が要る

サインインし直した後に、サーバを起動し直す必要は無い。

**無人で動かすとき**（nagent の worker など）: SSO はセッションの期限が来ると、人がサインインし直すまで
使えない。`profile` には、サインインの要らないプロファイルを書く。たとえば、次の節のポリシーだけを
付けた IAM ユーザーのアクセスキーや、IAM Roles Anywhere の `credential_process` である。
Google Cloud は、組織が再認証の期限を設けていなければ、サインインしたまま使える。

**無視するもの**: 環境変数の `AWS_*` と `GOOGLE_APPLICATION_CREDENTIALS`。エージェントを
どの環境から起動しても、config に書いたアカウントで動く。

**使えないもの**: `credential_source` を使うプロファイル、端末での入力を求める
`credential_process`、サービスアカウントの鍵ファイル、利用者本人のサインイン以外の ADC。

1 つのサーバが扱うのは、AWS のプロファイル 1 つと Google Cloud の主体 1 つである。
別のアカウントを使うには、`serve --config <ファイル>` で別の名前の登録を足す
（[書き方](#別のアカウントの登録を足す)）。

## 読み取りだけの主体を作る

サーバは、設定した主体に許されたことをすべてでき、読めるものはすべて読む。
エージェントに見せてよいものだけを読める主体を渡す。

**AWS**: 次のポリシーを付けたロールかユーザーと、そのプロファイル。

```json
{
  "Version": "2012-10-17",
  "Statement": [
    { "Effect": "Allow", "Action": "s3:ListAllMyBuckets", "Resource": "*" },
    { "Effect": "Allow", "Action": ["s3:ListBucket", "s3:ListBucketVersions"],
      "Resource": "arn:aws:s3:::example-bucket" },
    { "Effect": "Allow", "Action": ["s3:GetObject", "s3:GetObjectVersion"],
      "Resource": "arn:aws:s3:::example-bucket/*" }
  ]
}
```

`s3:ListAllMyBuckets` は `list_buckets` に、`s3:ListBucketVersions` と `s3:GetObjectVersion` は
版の一覧と指定に使う。要らないものは外す。

自分の KMS の鍵で暗号化したオブジェクトには、その鍵への `kms:Decrypt` も要る。次の文を上のポリシーに
足すと、同じ鍵をほかの用途に使っていても、このバケットのオブジェクトだけに許せる。

```json
{
  "Effect": "Allow",
  "Action": "kms:Decrypt",
  "Resource": "arn:aws:kms:ap-northeast-1:<アカウント ID>:key/<鍵の ID>",
  "Condition": {
    "StringEquals": { "kms:ViaService": "s3.ap-northeast-1.amazonaws.com" },
    "StringLike": { "kms:EncryptionContext:aws:s3:arn": [
      "arn:aws:s3:::example-bucket", "arn:aws:s3:::example-bucket/*"
    ] }
  }
}
```

リージョンはバケットのもの。鍵は別名でなく ID で書く。バケットの ARN は 2 つとも要る。S3 バケットキーを
使って保存したオブジェクトには 1 つ目が、使わないものには 2 つ目が当てはまる。鍵のポリシーの側でも、
そのアカウントの IAM ポリシーに判断を任せている必要がある（コンソールで作った鍵はそうなっている）。
別のアカウントの鍵なら、鍵のポリシーで自分のアカウントか主体を許す。

普段サインインしているプロファイルからロールを引き受けるには、次のように書く。

```ini
[profile example-readonly]
role_arn = arn:aws:iam::<アカウント ID>:role/<ロール名>
source_profile = <サインインしているプロファイル>
region = ap-northeast-1
```

ロールの信頼ポリシーでは、サインインしている主体に `sts:AssumeRole` を許す。別のアカウントから
引き受けるなら、その主体の側にも同じ権限が要る。

**Google Cloud**: バケットを読めるサービスアカウントと、それに成り代わる権限。コンソールで作ってもよい。

```bash
gcloud iam service-accounts create bucket-reader --project=example-project
```

```bash
gcloud storage buckets add-iam-policy-binding gs://example-bucket --member="serviceAccount:<そのメールアドレス>" --role=roles/storage.objectViewer
```

```bash
gcloud iam service-accounts add-iam-policy-binding "<そのメールアドレス>" --project=example-project --member="user:<自分のメールアドレス>" --role=roles/iam.serviceAccountTokenCreator
```

```bash
gcloud services enable iamcredentials.googleapis.com --project=example-project
```

そのうえで、config に `impersonate_service_account` を書く。書かなければ、利用者本人として動く。
`list_buckets` には、プロジェクトの `storage.buckets.list` も要る。
`roles/storage.objectViewer` には含まれず、`roles/storage.bucketViewer` には含まれる。

## 設定を確かめる

```bash
bucket-mcp doctor s3://example-bucket/path/to/object gs://example-bucket/path/to/object
```

`doctor` は、config に書いた資格情報を取り、渡したアドレスをサーバと同じやり方で読んで、足りない権限の
名前を示す。読むだけで、何も変えない。オブジェクトは先頭の 1 バイトだけを読み、表示しない。

- 自分の端末で流す。エージェントのシェルでは、サンドボックスが資格情報を隠すので、サーバが動いていても
  失敗する
- `--config` を付けて登録したサーバを確かめるときは、同じ `--config` を渡す
- 中身を読めるかを確かめるには、オブジェクトのアドレスを渡す。バケットだけのものと、`/` で終わるものは、
  一覧だけを確かめる
- `[FAIL]` は直す必要があるもので、終了コードが 1 になる。`[NOTE]` は、挙げたツールか引数だけが
  使えないものか、無視した環境変数の知らせ。`[SKIP]` は確かめなかったもの

サーバの登録のしかたは確かめない。エージェントが、端末とは違う `PATH` やプロキシでサーバを起動することもある。

## 登録する

実行ファイルは絶対パスで書く（`which bucket-mcp` で分かる）。

### Claude Code

```bash
claude mcp add -s user bucket-mcp -- /opt/homebrew/bin/bucket-mcp serve
```

Claude Code は MCP サーバをサンドボックスの外で動かすので、資格情報のファイルを隠したままで
動く。隠す設定は自分で書く。セッションの起動のしかたによっては、既定のままだと読めるためである。
`~/.claude/settings.json` に次を足す。

```json
{
  "sandbox": {
    "enabled": true,
    "failIfUnavailable": true,
    "allowUnsandboxedCommands": false,
    "filesystem": {
      "denyRead": ["~/.aws", "~/.config/gcloud"],
      "denyWrite": ["~/.aws", "~/.config/gcloud", "~/.config/bucket-mcp"]
    }
  },
  "permissions": {
    "deny": [
      "Read(~/.aws/**)", "Read(~/.config/gcloud/**)",
      "Edit(~/.aws/**)", "Edit(~/.config/gcloud/**)", "Edit(~/.config/bucket-mcp/**)"
    ]
  }
}
```

`permissions.deny` はサンドボックスの外で動く Read と Edit のツールに、`sandbox.filesystem` は
シェルのコマンドに効く。`allowUnsandboxedCommands` が既定のままだと、サンドボックスが止めた
コマンドを外でやり直すことがあり、そこではファイルが読める。`failIfUnavailable` が既定のままだと、
サンドボックスを起動できないとき、コマンドはサンドボックスなしで動く。プロジェクト側の設定は
これより優先されるので、`sandbox.enabled` を `false` にしているプロジェクトでは、シェルの
コマンドからファイルがまた読めるようになる。

Claude Code も nagent も、長いツールの結果はファイルに移し、モデルには一部だけを見せる。
それが妨げになるなら、config の `read_default_bytes` と `list_default` を小さくする。

### nagent

`~/.config/nagent/mcp.json` に次を書く。

```json
{
  "mcpServers": {
    "bucket-mcp": { "command": "/opt/homebrew/bin/bucket-mcp", "args": ["serve"] }
  }
}
```

nagent は、コマンドが資格情報のファイルを読む前に、もともと利用者に尋ねる。read-only の間は、
読むだけのものも、許可済みのものも含めて、MCP のツールを呼ぶたびに尋ねる。単発実行では答える人が
いないので断る。単発実行には `--allow 'mcp__bucket-mcp__*'` を渡し、config で read-only を
オンにしているなら `--writable` も渡す。ツールの呼び出しは 60 秒で打ち切られるので、大きなものを
`download_object` で取るときは `[mcp].call_timeout_sec` を延ばす。60 より小さくはしない。
`download_objects` は 50 秒かかることがあり、超えると nagent はサーバを止める。

### 別のアカウントの登録を足す

config をもう 1 つ作り、`--config` で指す登録を別の名前で足す。JSON の登録では次のように書く
（nagent の `mcp.json` の例）。

```json
{
  "mcpServers": {
    "bucket-mcp": { "command": "/opt/homebrew/bin/bucket-mcp", "args": ["serve"] },
    "bucket-mcp-other": {
      "command": "/opt/homebrew/bin/bucket-mcp",
      "args": ["serve", "--config", "/Users/<ユーザー名>/.config/bucket-mcp/other.toml"]
    }
  }
}
```

- `--config` とファイルは、`args` の別々の要素にする。`"--config <ファイル>"` と 1 つの要素に
  まとめると、`unknown flag` で起動に失敗する。MCP クライアントは `args` をシェルに通さず、
  1 つの要素を 1 つの引数として渡すためである
- ファイルは絶対パスで書く。先頭の `~/` はサーバが展開するが、`$HOME` などの環境変数は展開しない
  （クライアントが展開することはある）
- nagent の単発実行で使うなら、この登録の分の `--allow 'mcp__bucket-mcp-other__*'` も渡す

Claude Code では、次のコマンドで足せる。

```bash
claude mcp add -s user bucket-mcp-other -- /opt/homebrew/bin/bucket-mcp serve --config ~/.config/bucket-mcp/other.toml
```

### サンドボックスから書き込ませないもの

次のどれかを書き換えられると、サーバを別の主体で動かされるか、サンドボックスの外で、利用者の
資格情報を持ったコマンドを起動される。

- MCP サーバの登録ファイル（`~/.claude.json`、プロジェクトの `.mcp.json`、
  `~/.config/nagent/mcp.json`）
- `bucket-mcp` の実行ファイルと config
- `~/.aws/` の全体。`credential_process` は `config` だけでなく `credentials` に書いても動く
- `~/.config/gcloud/application_default_credentials.json`

## ダウンロードを確認なしで許すか

ほかのツールは読むだけである。`download_object` と `download_objects` は、次の範囲で書き込む。

- 書くのは `<work_dir>/bucket-mcp/` の下だけ（`download_objects` は、呼び出しごとに作るフォルダの中）。
  そこにあるリンクはたどらず、このサーバの
  config のディレクトリや、資格情報や設定の置き場には書かない
- 既存のファイルを置き換えるのは、`download_object` に `overwrite` を渡したときだけ
- ファイルが目的の名前で現れるのは、最後まで届き、大きさが合ったときに限る。提供元がオブジェクト
  全体のチェックサムを返すときは、それも合ったときに限る（S3 は、分割で上げたものには返さないことがある）
- `download_object` は 1 回に `download_max_bytes` まで、`download_objects` は 1 回に `batch_max_bytes` まで
  （どちらも、変えなければ 1 GiB）。呼び出しの回数には上限が無い

中身は判断しない。他人が書いたオブジェクトも、そのまま手元のディスクに届き、エージェントが
読むことがある。また、どのツールでも、他人のバケットを読むと、こちらの主体とアドレスが相手の
ログに残る。

download の途中でサーバが強制終了されると、`.bucket-mcp-*.part` か空のファイルや、`.jsonl` の無い
`batch-…` のフォルダが残ることがある。後から自動では消さない。

## 確かめた環境

macOS（arm64）では、すべてのツールを実物の S3 と GCS のバケットで確かめ、バケットの一覧と
オブジェクトの読み取りは、サンドボックスを有効にした Claude Code と nagent のセッションからも
確かめた。Linux では試験だけを流し、実物のバケットは読んでいない。Windows 版は配布するが、
動かしていない。記録は docs/ja/work にある（[ツール](docs/ja/work/phase3-check.ja.md)、
[`doctor` と KMS](docs/ja/work/phase5-measurement.ja.md)、
[多数のオブジェクト](docs/ja/work/phase6-measurement.ja.md)）。

## 文書

[要件](docs/ja/bucket-mcp-rfp.ja.md)・[アーキテクチャ](docs/ja/architecture.ja.md)・
[詳細設計](docs/ja/design.ja.md)

## ライセンス

MIT
