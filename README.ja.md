# bucket-mcp

Amazon S3 と Google Cloud Storage を読み取る MCP サーバ。エージェントのサンドボックスで
クラウドの資格情報ファイルを閉じたまま、オブジェクトの一覧と読み取りをできるようにする。
資格情報を開くのは、サンドボックスの外で動くこのサーバだけである。

**開発中。** まだリリースは無い。要件と設計は [docs/ja](docs/ja/bucket-mcp-rfp.ja.md) にある。

[English](README.md)

## ビルド

```bash
make build    # → dist/bucket-mcp
make check    # vet、試験、ビルド
```

## ライセンス

MIT
