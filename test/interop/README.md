# 相互運用の試験

[ADR-0010 §4](../../project/adr/0010-verification.md) の「実機で確かめてから確定する」項目と、[ADR-0007](../../project/adr/0007-receiver-capabilities.md) の能力の表を、実際のサーバーで確かめる。

## 構成

| 名前 | 実装 | 役割 |
| --- | --- | --- |
| `mastodon.test` | Mastodon 4.7.3 | secure mode（`AUTHORIZED_FETCH=true`） |
| `open.test` | Mastodon 4.7.3 | secure mode なし |
| `misskey.test` | Misskey 2026.10.0 | |
| `gts.test` | GoToSocial 0.22.1 | |
| `akkoma.test` | Akkoma 3.20.0 | 公開のイメージがないので、リリースの zip から作る |
| `my.test` | `my` 0.3.2 | |
| `relay.test`, `rotate.test`, `samekey.test` | `probe/` | 試験のプロセスの中で動く検証用リレー |
| `live.test` | このリレー | `stack.sh live` で作るコンテナ。DB は試験環境の Postgres の `relay` |

- `stack/` が Docker Compose の定義。Caddy が私設 CA の証明書で TLS を終端し、ホスト名で振り分ける。検証用リレーへは `host-gateway` を通ってホストの `127.0.0.1:18680` に届く。
- サードパーティのイメージはダイジェストで固定する。Mastodon の `v4.7.3` タグはリリースの後に作り直されたため、リリースのときのダイジェストを使う。
- 届いたかは、相手の API ではなく DB を直接見て判定する。API の検索は、知らない投稿を取得しに行くので結果を変えてしまう。

`probe/` はリレーの始まりではなく、試験の道具である。記録をメモリーに置き、再送せず、渡し方を自分では選ばない。何をどの形で送るかは試験が決める。

## 動かし方

```sh
test/interop/stack.sh up       # 3 分ほど。test/interop/.state に証明書・秘密・トークンを置く
go test -tags interop -count=1 -timeout 40m ./test/interop/
test/interop/stack.sh live     # このリレーを作り直して live.test として動かす
go test -tags interop -count=1 -timeout 60m -run TestLive ./test/interop/
test/interop/stack.sh live-stop
test/interop/stack.sh logs     # 各コンテナのログを .state/logs に書く
test/interop/stack.sh down     # コンテナ、ボリューム、.state を消す
```

- 結果は `.state/results.md` に、場面ごとの送り手 × 受け手の表で出る。`○` は届いた、`×` は届かなかった、`!` は試験の期待と違ったもの。
- 期待は `capabilities_test.go` にまとめ、ADR-0007 §2 の表と対応させている。`!` が出たら、実装の版が変わったのか試験の誤りかを確かめ、ADR とこのファイルを一緒に直す。
- 検証用リレーの鍵と参加の記録は `.state/<host>.json` に残す。相手は鍵を覚え、`Follow` を 1 度しか送らないので、2 回目以降の実行でも同じものを使う。
- `TestKeyChangeSameID` は Misskey に古い鍵を 12 時間覚えさせる。もう一度試すには環境を作り直す。
- 試験の外で `.state` の参加の記録と相手の DB が食い違ったら、環境を作り直す。
- `TestLive` は、すべてのサーバーを `live.test` に参加させ、各サーバーの公開投稿とその編集が、ほかのすべてのサーバーに届くかを見る。`TestLiveCondition` は、リレー全体の条件を `live.test` の管理 API で変え、タグ付きの投稿だけが届くかを見る（Akkoma の投稿は URI だけで届くので、リレーの取得も確かめる）。`TestLiveAdmin` は、各サーバーの管理者が自分のアカウントで `live.test` にログインし、自分のサーバーだけを扱えるかを見る。どれも `live.test` が動いていなければ飛ばす。
- `TestLiveKinds` は、投稿と編集のほかにリレーが流すすべての種類（未収載の投稿、ブーストと取り消し、いいね、ピン留め、プロフィール、削除）を、`TestLiveAccounts` は使い捨てのアカウントの引っ越しと削除を、`TestLiveLeave` は脱退した後に何も流れず、参加し直せば流れることを見る。
- 検証用リレーの試験（`TestAnnounce` と `TestForward*` など）は、`live.test` を止めて動かす。動いていると、同じ投稿を `live.test` が先に届けてしまう。
- `live.test` の設定は管理 API で変える。試験は、コンテナのログにある登録の URL で運営者になり、発行した API トークンを `.state/live-token` に残す。URL は起動から 1 時間で切れるので、切れていたら `stack.sh live` をやり直す。
- `INTEROP_LISTEN` は検証用リレーが待ち受けるアドレス（既定は `127.0.0.1:18680`）を変える。
- `INTEROP_CAPTURE` にディレクトリを渡すと、検証用リレーの inbox に届いた本文を、届いた順・送り手・種類の名前で 1 件ずつそこに書く。受付の試験に使う実物のアクティビティは、こうして集めた。

## 実際に待つ箇所

届くことは、相手の DB を見に行って確かめる。次は、相手の時計・キャッシュ・内部の処理を外から動かせず、終わりを知らせる合図もないので、決めた時間だけ待つ。相手が遅ければ、この待ちが足りずに失敗することがある（[ADR-0010 §6](../../project/adr/0010-verification.md)）。

| 箇所 | 待つ時間 | 理由 |
| --- | --- | --- |
| 「届かない」ことの判定すべて | `quiet`（12 秒） | 相手が何もしなかったことを知らせるものがない |
| `TestEdit`・`TestEditDelayed` の編集の前 | 2 秒 | 相手は編集を秒単位の時刻で見分ける |
| `TestEditDelayed` の転送の前 | 3 分 5 秒 | Mastodon が投稿をキャッシュしている時間そのものを確かめる |
| `TestForwardDelete` の転送の前 | 5 秒 | 送り手が自分で消しに行く相手を、先に済ませておく |
| `changeKey` の後 | 10 秒 | 相手が新しい鍵の `Update` を処理し終える |
| 検証用リレーが `Accept` を返す前 | 0.5 秒 | 相手が `Follow` を保存するのは、`202` を受け取った後になることがある |
