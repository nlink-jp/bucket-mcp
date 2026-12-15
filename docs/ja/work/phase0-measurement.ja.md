# Phase 0 実測: MCP サーバはサンドボックスの外で資格情報を読めるか

> 実施: 2026-12-15
> 対象: RFP §4 Phase 0（Claude Code と nagent）
> 状態: 完了。前提は両方のランタイムで成り立つ。ただし Claude Code では、資格情報を隠す設定を明示する必要がある

## 測り方

`scratchpad` に、資格情報を開けるかどうかだけを返す MCP サーバ（プローブ）を置いた。プローブは次を返し、
ファイルの中身は返さない（開いて 1 バイト読み、捨てる）。

- 開けるか: `~/.aws/config`、`~/.config/gcloud/application_default_credentials.json`、`~/.config/gcloud/credentials.db`
- 一覧できるか: `~/.aws/sso/cache`（この機械の AWS は SSO）
- TCP 443 でつながるか: `s3.amazonaws.com`、`storage.googleapis.com`、`oauth2.googleapis.com`

利用者の設定ファイル（Claude Code の settings、nagent の `mcp.json`・`policy.toml`）は変えていない。
どちらのランタイムも、別の設定を渡した単発実行（`-p`）で測った。

## 基準（サンドボックスの外から直接）

すべて開けて、3 ホストすべてにつながった。

## nagent（v0.16.0）

**設定**: 利用者の `config.toml` の写しに `trusted_projects` で scratchpad のプロジェクトだけを足し、
そのプロジェクトの `.mcp.json` にプローブを置いた。写しは測定後に消した。

| 確かめたこと | 結果 |
|---|---|
| MCP サーバのプロセスから資格情報を開けるか | **開けた**（3 ファイルとも `readable`、SSO キャッシュ `listable(9 entries)`、3 ホストとも `connect_ok`） |
| MCP サーバの起動方法（コード） | `internal/mcp/client.go:175` の `exec.Command(cfg.Command, cfg.Args...)`。`sandbox-exec` では包まない。`sandbox-exec` で包むのはシェル（`shell_exec`）とファイルを読む子プロセスだけ |
| シェルから資格情報を読めるか | **規則の層が断った**: `references credential material — nobody to ask in one-shot mode`。対話なら運用者に尋ねる（手引き §6.5・§6.6） |
| シェルの OS の層（read・write レーンで資格情報を開けないこと） | 手引き §6.4・§6.6 に記載があり、プロファイルの規則は `internal/sandbox/lane.go:297` にある。**ここでは単独では測っていない**。規則の層を避けて書く必要があり、それは避けた |

**設計に効く事実**: read-only の天井のとき、nagent は MCP のツールを、`readOnlyHint` に関わらず毎回尋ね、
答える人のいない単発実行では断る
（`read-only is on, and this tool runs on another server the ceiling cannot bound`）。read-only を config でオンにした
設定で測ったので、`-p` では `--writable` と `--allow 'mcp__<server>__*'` が要った。
bucket-mcp の側では変えられない（ランタイムの判断）。README のランタイム別の登録例に書く。

## Claude Code（2.1.345）

**文書**: 「Command hooks and local MCP servers run outside the sandbox, with the same access you have.」
（https://code.claude.com/docs/en/sandbox-reference.md#what-runs-outside-the-sandbox）。

**設定**: 単発実行に `--setting-sources user`（プロジェクトの設定は読まない）と、測定用の `--settings` を渡した。
測定用の設定は共通で `sandbox.enabled: true`、`allowUnsandboxedCommands: false`、`autoAllowBashIfSandboxed: true`。
`--mcp-config` と `--strict-mcp-config` でプローブだけを登録した。モデルは `claude-haiku-5-5`。

### MCP サーバの側

サンドボックスを有効にし、`denyRead` と `permissions.deny` の両方で資格情報を塞いだ設定でも、
プローブは **3 ファイルとも `readable`**、SSO キャッシュは `listable(9 entries)`、3 ホストとも `connect_ok` だった。
**前提は成り立つ。**

### シェルの側（読み取り）

`head -c 1 <ファイル> > /dev/null` と `ls ~/.aws/sso/cache > /dev/null` を 1 つずつ実行した。
対照の `~/.zshrc` は、読み取りを試した 4 通りすべてで読めた。

| 足した設定 | 起動した環境 | `~/.aws`・`~/.config/gcloud` | 止めた層 |
|---|---|---|---|
| `denyRead` と `permissions.deny` の `Read(...)` | デスクトップアプリのセッションの中 | 読めない | 実行前の権限の規則 |
| `denyRead` だけ | 同上 | 読めない（`Operation not permitted`） | OS |
| なし（既定のまま） | 同上 | **読めた** | なし |
| なし（既定のまま） | 環境変数を絞り、端末からの起動に近づけた | 読めない（`Operation not permitted`） | OS |

既定のままで読めた設定でも、サンドボックス自体は効いていた（同じ設定で `~/.config/nagent/config.toml` への追記は断られた）。

文書では、2.1.341 以降はこれらの場所を既定で隠すが、デスクトップアプリの一部のセッションは例外で、
どのセッションが隠すかは変わりうるとされている
（https://code.claude.com/docs/en/sandbox-reference.md#hidden-credentials-in-claude-desktop）。測定はこの例外と合う。
**したがって既定に頼らず、隠す場所を明示する必要がある。**

### シェルの側（書き込み）

`true >> <ファイル>`（0 バイトの追記で、中身は変えない）は、`~/.claude.json`、`~/.claude/settings.json`、
`~/.config/nagent/config.toml` の 3 つとも `operation not permitted` だった。シェルから MCP の登録
（`~/.claude.json`）を書き換えて、サンドボックスの外で動くプログラムを増やすことはできない。

### 測っていないこと

- Claude Code の Read ツール。文書では、サンドボックスが隠した場所も Read ツールは読める。塞ぐには
  `permissions.deny` に `Read(~/.aws/**)` と `Read(~/.config/gcloud/**)` が要る。
- プロジェクトの `.mcp.json` など、作業ディレクトリの中の登録ファイルへの書き込み。
- 最初に用意した、変数とループを使うコマンドは、事前に検査できないとして実行前に断られた。結果は上の表に含めていない。

## 設計に効く事実

- bucket-mcp の README の Claude Code の節には、登録例と並べて、資格情報を隠す設定を明示で書く
  （`sandbox.filesystem.denyRead` と、Read ツール用の `permissions.deny`）。「新しい版なら既定で隠れる」とは書かない。
- nagent の節には、read-only の単発実行に `--writable` と `--allow` が要ることを書く（上記）。

## 運用者の設定で、前提が崩れるとき

- プロジェクトの `.claude/settings.local.json` が `sandbox.enabled: false` なら、そのプロジェクトでは
  ユーザー設定でサンドボックスを有効にしていても、Bash はサンドボックスの外で動き、資格情報を読める。
  プロジェクトの local がユーザー設定に勝つためである。
- ユーザー設定でサンドボックスを有効にしていても、`denyRead` と `Read(...)` の拒否規則が無ければ、
  デスクトップアプリのセッションでは既定に頼れない。
