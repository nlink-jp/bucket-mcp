# Phase 5 の実測の記録

> Date: 2026-12-16
> 対象: 開発計画 Phase 5 の 2。バケットと主体は `scripts/live` で作った

## GCS: 一覧の権限の無い主体と、無いオブジェクト

主体は、`storage.objects.get` を持ち `storage.objects.list` を持たないサービスアカウント
（バケットの `roles/storage.legacyObjectReader`）。JSON API に `curl` で直接送った。

| 要求 | 応答 |
|---|---|
| あるオブジェクトのメタデータ | 200 |
| 無いオブジェクトのメタデータ | 404、理由 `notFound` |
| 無いオブジェクトの中身（`alt=media`） | 404、本文は JSON でない |
| オブジェクトの一覧 | 403 |

一覧の権限を持つ主体（`roles/storage.objectViewer`）でも、無いオブジェクトのメタデータは同じ 404 だった。
S3 は、一覧の権限の無い主体には 403 を返して有無を伏せる。GCS は伏せないので、403 の文言に
「オブジェクトが無いこともある」を足さない（詳細設計 §10.2）。

## S3: `kms:Decrypt` の無い主体

顧客管理の KMS の鍵 1 つで、2 つのバケットのオブジェクトを暗号化した（S3 バケットキーを使うものと使わないもの）。
主体は 2 つのロールで、どちらも両方のバケットの `s3:GetObject` を持つ。片方は KMS の権限を持たない。もう片方は、README の
ポリシー（`kms:ViaService` と `kms:EncryptionContext:aws:s3:arn` で 1 つ目のバケットに絞った `kms:Decrypt`）を持つ。
aws CLI で測った。2 種類のオブジェクトの結果は同じだった。

| 主体 | バケット | HeadObject | GetObject |
|---|---|---|---|
| KMS の権限なし | 両方 | 200、`aws:kms` | 403 `AccessDenied` |
| README のポリシー | 1 つ目 | 200、`aws:kms` | 200 |
| README のポリシー | 2 つ目 | 200、`aws:kms` | 403 `AccessDenied` |

- アーキテクチャ §4.7 の前提のとおり、メタデータには `kms:Decrypt` が要らない
- README のポリシーは、同じ鍵を使う別のバケットの中身を通さない
- `x-amz-checksum-mode: ENABLED` を付けた HeadObject も、`kms:Decrypt` の無い主体に 200 を返した。応答にはチェックサムが
  無く、足りない権限も示されない。権限のある主体への応答にはある
- AWS 管理の鍵（`aws/s3`）で暗号化したオブジェクトは、同じアカウントの主体なら `kms:Decrypt` が無くても読めた

## 実機の試験

`make live`。サーバと `doctor` を同じ 2 つのロールで動かし、aws CLI の成否と同じ結果になった。中身を拒まれたものは、
`read_object`・`download_object`・`doctor` のどれも `kms:Decrypt` を示した。GCS の `doctor` は、一覧の権限の無い主体で
中身を読め、一覧だけを NOTE にした。CMEK は実物では試していない。
