# ADR-0014: 道具

- Status: Accepted
- Date: 2026-12-13
- Deciders: @rosylilly

## Decision（決定）

| 用途 | 道具 |
| --- | --- |
| SQL から型付きのコードを作る（[ADR-0003](0003-state-storage.md) §3） | sqlc。方言ごとにクエリのファイルを分ける |
| SQLite のドライバー | `modernc.org/sqlite`（cgo なし、[ADR-0001](0001-application-architecture.md) §3） |
| PostgreSQL のドライバー | pgx v5 をそのまま使う。sqlc の出力も pgx 向けにする |
| スキーマの適用（ADR-0003 §4） | schemycro。`relay schema apply` で明示的に適用する |
| 管理 API の仕様（[ADR-0009](0009-administration.md) §5） | OpenAPI 3。サーバーは oapi-codegen、画面の型は openapi-typescript で作る |
| 管理画面 | React と Vite。パッケージの管理と実行は bun。作った結果はリポジトリに置かず、`task build` と CI が作ってバイナリに含める。作らずに `go build` したバイナリでは、画面の代わりに「作られていない」と見せる |
| 運営者のログイン（[ADR-0009](0009-administration.md) §2） | パスキーは go-webauthn、OIDC は go-oidc と golang.org/x/oauth2 |
| 作業の手順 | Taskfile（go-task） |
| ライセンス | AGPL-3.0-only |

- Go の道具（sqlc、oapi-codegen など）は、`tools/go.mod` の `tool` 指令で版を固定し、`go tool` で動かす。
- 生成したコードはリポジトリに含める。生成し直して差分が出れば、検査で落とす。

## 理由

- sqlc は PostgreSQL と SQLite の両方を扱い、方言ごとの SQL から、実行時の仕組みを持たないコードを作る。ADR-0003 §3 の「方言ごとに書き、型の付いたコードを生成する」にそのまま合う。
- pgx をそのまま使うと、`LISTEN` / `NOTIFY`（[ADR-0002](0002-log-and-brokers.md) §7）とまとめての送信が使える。SQLite の側は `database/sql` のままにし、方言の差はアダプタの中に閉じる。
- 管理 API は CLI と外部の道具からも使うので、HTTP と JSON のまま読める OpenAPI にする。
- 生成物を含めると、道具を入れていない環境でもビルドでき、差分で生成し忘れが分かる。

## 採らなかった案

- **Jet**: 型の付いた組み立てができるが、SQL ではなく Go でクエリを書くことになる。
- **手書きの `database/sql`**: 道具が要らないが、ADR-0003 §3 に反する。
- **ncruces/go-sqlite3**: SQLite の本体に近いが、WebAssembly の実行の分だけ起動と記憶が重い。
- **Protobuf と Connect**: 型は強いが、curl や外部の道具から使いにくい。
- **Svelte、Solid**: 出力が小さいが、表と入力と多言語の部品が少ない。
- **pnpm、npm**: 標準の Node で動くが、bun より遅い。
- **Make**: どこにでもあるが、生成の手順の依存と差分の扱いが書きにくい。
- **Apache-2.0、MIT**: 広く使えるが、改変したリレーを運営する人に変更の公開を求められない。

## 見直す条件

- sqlc が、使う方言の構文に追いつかなくなったとき。
- 生成の道具の出力が、ADR-0001 §5 の依存の向きと合わなくなったとき。
