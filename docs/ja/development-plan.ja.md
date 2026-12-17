# 開発計画: bucket-mcp

> Date: 2026-12-15
> Status: 承認済み（2026-12-16）。Phase 5 も同日承認。Phase 6 は 2026-12-18 に承認
> 上位文書: [bucket-mcp-rfp.ja.md](bucket-mcp-rfp.ja.md)、[architecture.ja.md](architecture.ja.md)、[design.ja.md](design.ja.md)

各段の終わりの条件を満たしてから次へ進む。試験は実装と同じコミットに入れ、コミットの前に `go test -race ./...` を通す。
設計を変えるときは、文書を先に直して承認を得る。

## Phase 0: 前提の実測（完了）

[work/phase0-measurement.ja.md](work/phase0-measurement.ja.md)。

## Phase 1: 設計（完了、2026-12-16）

- アーキテクチャ・詳細設計・開発計画を日英で書く
- 独立検証は、RFP と組織の記録に照らして 1 回、直した差分にもう 1 回。それで打ち切る
- **終わりの条件**: アーキテクチャ §6 の変更を含めて承認を得ること。承認された変更を RFP に反映すること

## Phase 2: 中核（完了、2026-12-16）

1. 骨組み（CONVENTIONS Phase 2、Go）。`_wip/bucket-mcp` を git リポにする
2. `config`・`objuri`・`toolerr`・`textpage`（上流に触れない部品）
3. `store` と続きのトークン、一覧を集める関数
4. `gcsstore`: ADC、`ListBuckets`・`List`・`Stat`・`Open`
5. `s3store`: 資格情報、リージョン、同じ 4 操作
6. ツール: `list_buckets`・`list_objects`・`stat_object`・`read_object`・`get_usage`

**終わりの条件**:
- 詳細設計 §11 の表のうち、`save`・同時の download・版・成り代わりを除く行が試験になっていること
- `make build` と `make vuln` が通ること
- Claude Code と nagent に登録し、サンドボックスで資格情報を読めないセッションから、自分のバケットの一覧と読み取りができること

4 と 5 は独立にレビューできる。

## Phase 3: 機能（完了、2026-12-16）

1. `list_object_versions` と `version` 引数
2. `save` と `download_object`
3. SA の成り代わり
4. 試験用バケットと読み取り専用の主体を作る（**利用者の作業**: AWS と GCP の作成と IAM の設定。手順はこちらが用意する）
5. 実機の E2E

**終わりの条件**:
- 詳細設計 §11 の表がすべて試験になっていること
- 実機の E2E が両プロバイダで通り、アーキテクチャ §7 の未測定の事項に答えが出ていること。答えが設計と違えば、文書を直して承認を得ること

## Phase 4: リリース（完了、2026-12-16、v0.1.0）

1. README と README.ja.md。次を含む
   - 読み取り専用の主体の作り方（AWS のポリシー、GCP の SA と成り代わり）
   - Claude Code と nagent の登録例。Claude Code では、資格情報を隠す設定（`sandbox.filesystem.denyRead` と `permissions.deny`）を並べる。nagent では、read-only の単発実行に `--writable` と `--allow` が要ることと、大きな download には `call_timeout_sec`（既定 60 秒）を延ばすことを書く
   - サンドボックスから書き込みを禁じるもの（アーキテクチャ §5 の一覧）
   - `download_object` を確認なしで許すかの判断材料
   - 無視する環境変数、使えないプロファイル（`credential_source`、端末での入力を求める `credential_process`）
   - 強制終了のときに残りうるファイル（`.part` と 0 バイトのファイル）
   - 確かめた環境。Windows は、配布するが実機では確かめない
2. CHANGELOG・AGENTS.md・CLAUDE.md
3. 独立検証は、詳細設計に照らして 1 回、直した差分にもう 1 回（2026-12-16 に 2 回とも済み。高の指摘は無く、2 回目は低だけ。どれも直した）
4. リリース（CONVENTIONS §Release Checklist）、util-series への統合、org profile、mcp-tactics の追随（他人のバケットを読むと相手のログに残ることを含む）、knowledge への還元

**終わりの条件**: 公開され、`check-org.sh` が通ること。

## Phase 5: doctor（完了、2026-12-16、v0.2.0）

1. 設計（アーキテクチャ §3.5・§4.7、詳細設計 §5.3・§12）。独立検証は 1 回、直した差分にもう 1 回。それで打ち切る
2. 実測: S3 で、`kms:Decrypt` の無い主体への HeadObject と GetObject の応答。GCS で、`storage.objects.list` の無い主体が無いオブジェクトを指したときの応答（403 なら、S3 と同じ「オブジェクトが無いこともある」を文言に足す）。S3 にバケット 2 つ・ロール・顧客管理の KMS の鍵、GCS にバケットとサービスアカウントを作る（**作る前に利用者の了承を取る**。鍵は削除の予約から消えるまで 7 日以上かかる）。結果を `docs/{ja,en}/work/` に残す。HeadObject も拒まれるなら、アーキテクチャ §4.7 を直して承認を得る
3. `s3store` と `gcsstore` の KMS の見分けと、エラーの表の文言
4. `s3store`・`gcsstore` の `Credentials`、`internal/doctor`、`cmd/doctor`
5. 実機の E2E（詳細設計 §11）。GCS は、2 で作ったバケットで流す。CMEK は偽サーバの試験だけ
6. README と README.ja.md: `doctor` の使い方（自分の端末で流す。エージェントのシェルでは正しい結果にならない。`--config` で登録したサーバには同じ `--config` を渡す）と、KMS を 1 つのバケットに絞るポリシーの例。CHANGELOG・AGENTS.md・CLAUDE.md（「標準出力は JSON-RPC 専用」を `serve` の規則と書き直す）
7. 独立検証（実装、1 回と直した差分に 1 回）、リリース、mcp-tactics に追随が要るかの確認、試験用の資源の削除

3 と 4 は独立にレビューできる。

**終わりの条件**: 詳細設計 §11 の v0.2.0 の行がすべて試験になり、E2E が通り、v0.2.0 が公開され、`check-org.sh` が通ること。

## Phase 6: まとめて取る（v0.3.0）

1. 設計（アーキテクチャ §3.6・§4.8〜§4.11、詳細設計 §3・§4・§7・§9.3・§13）。独立検証は、RFP と組織の記録に照らして 1 回、直した差分にもう 1 回。それで打ち切る（2026-12-18 に 2 回とも済み）
2. 実測: GCS の `startOffset`・`endOffset` の実物の動き（境目のキー、途中までのキー、続きのトークンとの併用）と、一覧の `crc32c`・`kmsKeyName`。S3 と GCS に試験用のバケットと読み取り専用の主体を作る（`scripts/live`。**作る前に利用者の了承を取る**）。結果は [work/phase6-measurement.ja.md](work/phase6-measurement.ja.md) に足す。設計と違えば、文書を直して承認を得る
3. キーの範囲: `objuri`、`store`、両プロバイダの `List`、`list_objects` の引数と説明文
4. `save` のフォルダと索引（§9.3）
5. `internal/batch` と `download_objects`、config の 2 つの上限、`get_usage`
6. 実機の E2E: 小さいオブジェクト 1,200 件（階層の違う同名、特殊な文字のキー、フォルダのオブジェクト、0 バイト、64 MiB を超える 1 件、S3 のアーカイブ層の 1 件を含む）を両プロバイダに置き、範囲の一覧とまとめ取りを、aws CLI と gcloud storage の一覧・大きさ・sha256 と突き合わせる。Claude Code と nagent から、CloudFront のログ 1 日分を取る
7. README と README.ja.md（使い方の例、フォルダと索引の形、強制終了で残りうるもの、`download_objects` を確認なしで許すかの判断材料、nagent の `call_timeout_sec` を 60 秒より短くしないこと）。CHANGELOG・AGENTS.md・`config.example.toml`
8. 独立検証（実装、詳細設計に照らして 1 回と、直した差分に 1 回）、リリース、mcp-tactics に追随が要るかの確認、試験用の資源の削除

3 と 4 は独立にレビューできる。3〜5 は、試験用の資源が要る 2 より先に実装した（2026-12-18）。2 で設計との違いが出たら、文書と実装を直してからリリースする。

**終わりの条件**:
- 詳細設計 §11 の v0.3.0 の行がすべて試験になり、E2E が両プロバイダで通ること
- 小さいオブジェクト 1,000 件が 1 回の呼び出しで、10 秒以内に保存されること（東京リージョンの S3、手元の回線）
- v0.3.0 が公開され、`check-org.sh` が通ること

## 利用者の作業が要るところ

| いつ | 何を |
|---|---|
| Phase 1 の承認 | アーキテクチャ §6 の変更の可否 |
| Phase 2 の終わりまで | `aws sso login`（期限切れのため） |
| Phase 3 の 4 | 試験用のバケットと主体の作成 |
| Phase 4 の後 | Claude Code の設定の見直し（README の設定例に照らす） |
| Phase 5 の 1 | `doctor` の設計の承認 |
| Phase 5 の 2 | 試験用のバケット・ロール・KMS の鍵・サービスアカウントを作ることの了承、`aws sso login` |
| Phase 6 の 1 | まとめ取りの設計の承認 |
| Phase 6 の 2 | 試験用のバケットと主体を作ることの了承、`aws sso login`、GCP の ADC |
