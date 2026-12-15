# bucket-mcp

Amazon S3 と Google Cloud Storage を読み取る MCP サーバ。エージェントのサンドボックスで
クラウドの資格情報ファイルを閉じたまま、オブジェクトの一覧と読み取りをできるようにする。
資格情報を開くのは、サンドボックスの外で動くこのサーバだけである。

**開発中。** まだリリースは無い。要件と設計は [docs/ja](docs/ja/bucket-mcp-rfp.ja.md) にある。

[English](README.md)

## ツール

| ツール | 内容 |
|---|---|
| `list_buckets` | 設定した AWS アカウントか Google Cloud プロジェクトのバケット |
| `list_objects` | 接頭辞の下のオブジェクト。1 階層ずつか、すべて |
| `list_object_versions` | 接頭辞の下のすべての版。削除されたものも含む |
| `stat_object` | 1 オブジェクトのメタデータ |
| `read_object` | オブジェクトの UTF-8 テキスト。1 ページずつ |
| `download_object` | 1 オブジェクトを、そのまま `<work_dir>/bucket-mcp/` に保存する |
| `get_usage` | 使い方の全体とエラーの表 |

`stat_object`・`read_object`・`download_object` には `version` を渡せる。
`read_object` は圧縮されたオブジェクトとバイナリを断るので、それらは download する。
読む側に課金されるもの（Requester Pays）は断る。

download が既存のファイルを置き換えるのは `overwrite` を渡したときだけである。ファイルが
目的の名前で現れるのは、最後まで届き、大きさとチェックサムが合ったときに限る。途中でサーバが
強制終了されると、`.bucket-mcp-*.part` か空のファイルが残ることがある。後から自動では消さない。

## 設定

[config.example.toml](config.example.toml) を `~/.config/bucket-mcp/config.toml` に写す。
書くのは AWS のプロファイル名と Google Cloud のプロジェクト（どちらか一方でもよい）で、
資格情報は書かない。サインインは普段どおり `aws sso login` と
`gcloud auth application-default login` で行う。環境変数の `AWS_*` と
`GOOGLE_APPLICATION_CREDENTIALS` は使わない。

`impersonate_service_account` を書くと、Google Cloud では利用者本人でなく、そのサービス
アカウントとして動く。利用者には、そのサービスアカウントに対する
`roles/iam.serviceAccountTokenCreator` が要る。サービスアカウントの鍵ファイルは使えない。

`bucket-mcp serve` を stdio の MCP サーバとして登録する。実行ファイルは、エージェントの
サンドボックスが書き込めない場所に置く。サンドボックスの外で資格情報を持って動くためである。
別のアカウントを使うには、
`serve --config <ファイル>` でもう 1 つ登録する。

## ビルド

```bash
make build    # → dist/bucket-mcp
make check    # vet、試験、ビルド
```

## ライセンス

MIT
