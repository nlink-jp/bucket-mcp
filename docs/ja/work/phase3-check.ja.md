# Phase 3 の確認記録: 試験用バケットでの実機試験

> Date: 2026-12-16
> 対象: `make live`（`internal/live`）。バケットと主体は `scripts/live` で作った

サーバは、ビルドした実行ファイルを stdio で動かした。正解は、同じ主体で動かした aws CLI・
gcloud storage・JSON API（`curl`）の結果から取った。

## S3

主体は、試験用バケットの一覧と読み取り、バケット名の一覧だけを許したロール。プロファイルの `role_arn` と
`source_profile` で引き受けた。

| 確かめたこと | 結果 |
|---|---|
| 現行のオブジェクト 11 個の一覧を、1・2・3・7・1,000 件ずつ取ってつなぐ | どれも作ったキーと、順序も含めて一致。`?`・`#`・`%25`・`+`・空白・日本語・`//`・`/` で終わるキーを含む |
| 版 16 個（削除マーカー 2 個を含む）の一覧を、1・2・3・5・1,000 件ずつ | aws CLI と同じ集合。どの件数でも同じ順序 |
| 途中に削除マーカーがあるオブジェクトの並び | S3 の応答は、版・削除マーカー・版・版。SDK の読み方では 1 件落ちる並び（詳細設計 §5.3） |
| すべての版の download（アーカイブ層を除く） | sha256 と大きさが aws CLI で取ったものと一致。分割で上げた 9 MiB、0 バイト、gzip、SSE-KMS を含む |
| `read_object` | 複数ページの日本語の文章、0 バイト、特殊なキーが読めた。gzip は `compressed`、バイナリは `not_text` |
| アーカイブ層（GLACIER） | `stat_object` は読めて `storage_class: GLACIER`。`read_object` と `download_object` は `archived` |
| 削除されたオブジェクト、削除マーカーの版 | `not_found`、`details.delete_marker: true` |
| 形の違う版の指定 | `invalid_arguments` |
| 暗号化の種類 | `sse-s3`・`sse-kms` |
| 同じ主体での書き込み | S3 が `AccessDenied` で拒んだ |

## GCS

主体は、試験用バケットに `roles/storage.objectViewer` だけを持つサービスアカウント。利用者の ADC から
`impersonate_service_account` で成り代わった。

| 確かめたこと | 結果 |
|---|---|
| 現行のオブジェクト 10 個の一覧を、1・2・3・7・1,000 件ずつ取ってつなぐ | どれも作ったキーと、順序も含めて一致。特殊なキーは S3 と同じ |
| 版 13 個（現行でないもの 3 個を含む）の一覧を、1・2・3・5・1,000 件ずつ | gcloud storage と同じ集合。どの件数でも同じ順序 |
| すべての版の download | sha256 と大きさが JSON API で取ったものと一致。9 MiB、0 バイト、gzip（展開されない）、アーカイブ層を含む |
| `read_object` | 複数ページの日本語の文章、0 バイト、特殊なキーが読めた。gzip は `compressed`、バイナリは `not_text` |
| アーカイブ層（ARCHIVE） | ほかの層と同じく、そのまま読めた |
| 削除されたオブジェクト | `not_found` |
| バケットの一覧 | 権限が無いので `access_denied`、`required_permission: storage.buckets.list` |
| 同じ主体での書き込み | GCS が `storage.objects.create` の不足で拒んだ |

## Linux

`make test` と同じ試験を、ネットワークを切った Linux のコンテナ（golang:1.26、一般ユーザー）で流し、すべて通った。
実物のバケットは読んでいない。

## 確かめていないこと

- Windows での動作
- Linux での、実物のバケットの読み取り
- エージェントのセッションからの、版・download・成り代わり。これらは試験のプログラムから stdio で確かめた
- サインインの期限切れのときの GCS の応答（模擬の認証サーバでは確かめた）
