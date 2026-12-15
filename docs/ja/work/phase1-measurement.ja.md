# Phase 1 実測: 設計の前提にした上流の振る舞い

> 実施: 2026-12-15
> 対象: RFP §4 Phase 1 の「設計の段で決める・実測する」3 項

どの測定も読み取りだけで、課金の対象になるヘッダは付けていない。自分のプロジェクト ID・バケット名・主体は記録しない。

## S3 の依存

Go 1.27.5、`config` v1.34.0、`service/s3` v1.119.0。

| 構成 | リンクされるモジュール | バイナリ（`-s -w`、darwin/arm64） |
|---|---|---|
| `config` ＋ `service/s3` | 18 | 10.3 MB |
| `config` ＋ 署名（`aws/signer/v4`）だけ | 14 | 9.3 MB |

すべて `github.com/aws/` のモジュールで、第三者のものは無い。`govulncheck` の検出は無し（前者の構成）。

SDK のソースで確かめたこと:
- プロファイルをコードで指定すると、環境変数の鍵より優先される。ただし、プロファイルが資格情報を定義していないと、
  コンテナの資格情報（`AWS_CONTAINER_CREDENTIALS_*`）、次に EC2 のメタデータへ進む
- `credential_process` は子プロセスで、環境は親のものを引き継ぐ。上限は 1 分だが、孫プロセスが標準出力を握っていると
  それを超えて待つ（独立検証の実測: 上限 1 秒で、戻るまで 6 秒）
- SSO のトークンを更新すると、キャッシュファイルを書き直す

ダミーの `credential_process` を、ダミーの設定ファイルで動かして確かめたこと（2026-12-16）:

| 確かめたこと | そのまま | `os.Stdin`・`os.Stderr` を null デバイスに差し替え |
|---|---|---|
| 子が標準入力を読み切った後、親に残るバイト | 0（MCP の要求を子が奪う） | 全部残る |
| 子の標準エラー | 親の標準エラーに出る | 出ない |
| 資格情報の取得 | 成功 | 成功 |

`credential_process` は `~/.aws/credentials` に書いても実行される（独立検証の実測）。

## S3: バケットのリージョン（匿名の HEAD）

| 問い合わせ先 | バケット | 応答 | `x-amz-bucket-region` |
|---|---|---|---|
| us-east-1 | us-east-1 の公開バケット | 200 | us-east-1 |
| us-east-1 | eu-central-1 のバケット | 301 | eu-central-1 |
| eu-west-1 | eu-central-1 のバケット | 301 | eu-central-1 |
| us-east-1 | Requester Pays のバケット | 403 | us-east-1 |
| us-east-1 | 存在しない名前 | 404 | なし |

## Requester Pays に、課金ヘッダなしで送ったとき

| 送信 | 応答 |
|---|---|
| S3、匿名の一覧 | 403 `AccessDenied`。文言は匿名であることを指摘する |
| S3、認証済みの一覧とメタデータ（2026-12-16） | 403 `AccessDenied`、文言は「Access Denied」だけ。権限不足と見分けられない |
| GCS、認証済みの `objects.list` | 400、JSON、`reason: "required"`、文言は「Bucket is a requester pays bucket but no user project provided.」 |
| GCS、認証済みの `alt=media` | 400、`text/html`、同じ文言だけ（理由のコードなし） |

GCS の文書は理由を `userProjectMissing` と書いているが、実物は `required` だった。両方を同じに扱う。

## GCS: quota project のヘッダ

- 文書: ヘッダで指定したプロジェクトに、その要求の料金が請求される。Requester Pays でないバケットでも同じ
  （https://docs.cloud.google.com/storage/docs/requester-pays 、
  https://docs.cloud.google.com/storage/docs/json_api/v1/parameters ）
- 実測: ヘッダなしで、利用者の ADC（`authorized_user`）による `buckets.list` と `objects.list` が 200
- 実測: `generateAccessToken` に存在しない SA を指定すると、ヘッダの有無に関わらず 404。quota project を求める
  エラーにはならなかった

## GCS: 中身の要求のエラーと範囲

- 存在しないオブジェクト: メタデータの要求は 404 の JSON（`notFound`）、`alt=media` は 404 の `text/html`
- 範囲の指定（`bytes=0-9`）は 206 と `content-range`。末尾を超える範囲は 416 の `text/html`

## 資格情報まわりの EDR から見える面

[architecture.ja.md §5](../architecture.ja.md) の表にまとめた。
