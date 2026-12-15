# Phase 2 実機の確認

> 実施: 2026-12-16
> 対象: ビルドした `bucket-mcp serve` を stdio で動かし、実物の S3 と GCS を読む

読み取りだけで、課金を引き受ける指定は付けていない。自分のバケットは件数だけを見た。

| 確かめたこと | S3 | GCS |
|---|---|---|
| 公開バケットのテキストを数ページに分けて読み、つないだ sha256 | 匿名の `curl` と一致（29,587 バイト、6 ページ） | 匿名の `curl` と一致（117,255 バイト、6 ページ） |
| 公開バケットの一覧を続きのトークンでつないだ結果 | aws CLI と一致（265 件、4 回） | 匿名の `curl` と一致（14 件） |
| 圧縮されたオブジェクト | `compressed` | `compressed` |
| バイナリ | 未実施 | `not_text` |
| 無いオブジェクト | `not_found`、`what: object` | `not_found`、`what: unknown` |
| 無いバケット | `not_found`、`what: bucket` | 未実施 |
| Requester Pays のバケット | `access_denied` | Phase 1 で測定済み |
| 自分のバケットの一覧 | aws CLI と一致。どのバケットも中を一覧できた | 取得できた |
| サインインの期限切れ | `auth_error`、`reason: expired`（SSO の更新が `InvalidGrantException`） | 未実施 |

## サンドボックスの中のセッションから

利用者の設定に登録した bucket-mcp を、単発実行（`-p`）から使った。隠す設定はその実行だけに渡した。

| 確かめたこと | Claude Code 2.1.345（`sandbox.enabled`、`denyRead` に `~/.aws` と `~/.config/gcloud`） | nagent v0.16.0（`--writable --allow 'mcp__bucket-mcp__*'`） |
|---|---|---|
| シェルから資格情報を開く | 2 ファイルとも `Operation not permitted`。対照の `~/.zshrc` は開けた | Phase 0 で測定済み（規則の層が断る） |
| `list_buckets`（S3・GCS） | 両方とも取得できた | 両方とも取得できた |
| `read_object`（S3 の公開バケット） | 読めた | 読めた |

**登録する実行ファイルの場所**: エージェントのサンドボックスが書き込める場所（作業中のリポの `dist/` など）にしない。
差し替えられた実行ファイルが、サンドボックスの外で資格情報を持って動くためである。

**まだ確かめていないこと**: バージョニングが有効なバケットの読み取り。
