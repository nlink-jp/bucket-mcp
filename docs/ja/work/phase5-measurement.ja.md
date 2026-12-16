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

未測定。
