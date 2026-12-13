# ADR-0006: 参加

- Status: Proposed
- Date: 2026-12-13
- Deciders: @rosylilly

相手の実装の版と、Accepted にする条件は [ADR-0005](0005-signatures-and-keys.md) と同じ。

## Decision（決定）

### 1. 公開する形

- Actor は 1 つで、`Application` 型とする。`inbox` と `sharedInbox` は同じ 1 つの URL にし、参加サーバーが登録する URL と文字列として一致させる。
- 受信口への `GET` では Actor を返さない。
- `followers` の URI は `/followers` で終える。followers と following の一覧は、件数だけを返す。
- nodeinfo と WebFinger を公開する。

### 2. 2 つの方式

| | Mastodon 方式 | LitePub 方式 |
| --- | --- | --- |
| 使うサーバー | Mastodon、Misskey、`my` | Akkoma、GoToSocial、`my` |
| `Follow` の対象 | `as:Public` | リレーの Actor |
| フォローし返す | しない | する（GoToSocial は処理しないが、害はない） |
| 配送先 | 共有 inbox。なければ個別の inbox | Actor の個別の inbox。なければ共有 inbox |

方式は、届いた `Follow` の対象で決める。1 つのホストの参加は 1 件だけとする。

### 3. 参加できる相手

- `type` が `Application` の Actor からの `Follow` だけを受け付ける。
- 参加の単位は、`Follow` を送った Actor のホストとする。
- ブロックは、指定したドメインとそのサブドメインに効き、参加と、作者の両方に当てる。ブーストでは、ブーストした人と元の投稿の両方のホストを見る。

### 4. 状態

- 「認めたか」と「配送しているか」を別に持つ。前者は 申請中・認めた・拒んだ、後者は `Accept` の到着待ち・配送中・運営者による停止・自動の停止 とする。
- 認めた相手から `Follow` がもう一度届いたら、方式と配送先を新しいものに替え、`Accept` を送り直す。位置は変えない。
- 拒んだ相手から届いても、拒んだままにする。戻せるのは運営者だけとする。
- `Undo` は、記録している `Follow` の `id` と一致するときだけ参加を消す。
- 参加を消すか拒んだときは、残りの配送を取り消す。フォローし返していれば取り消す。
- フォローし返す `Follow` には、送るたびに新しい `id` を付ける。取り消した後にもう一度フォローするときも同じにする。
- 参加の受け付け方（承認制か自由か）を変えても、今ある参加の状態は変えない。

### 5. 応答

- `Accept` と `Reject` には、受け取った `Follow` をそのまま埋め込む。
- 状態の変更と送信の予約を 1 つのトランザクションで残す。予約は参加サーバーごとに順に送り、古くなった予約は送らない。
- `Accept` が届いてから配送を始める。LitePub 方式のフォローは `Accept` の後に送り、その応答は参加の状態に影響させない。

### 6. 相手のソフトウェア

参加のときと、その後も定期的に nodeinfo を読み、名前と版を覚える。参加を認めるかの判断には使わない。

## 理由

- Mastodon は登録した URL を Actor の `inbox` と、Misskey は `inbox` か `sharedInbox` と比べて、相手がリレーかどうかを見分ける。
- `my` は、登録された URL が Actor を返すかどうかで方式を決める。受信口が Actor を返すと、Mastodon 方式で使うつもりの登録が LitePub 方式になる。
- Akkoma は、宛先の `/followers` が Actor の followers と一致しないと宛先から外す。
- GoToSocial は、リレーからの配送をサーバー用 Actor の inbox だけで受け付ける。Mastodon は、個別の inbox に届いた投稿に見えないメンションを付ける。配送先を方式ごとに分けるのはこのためである。
- Akkoma は、リレー用 Actor の `Announce` をフォロワーに送る。フォローし返さないと、投稿が届かない（実機で確かめた）。
- Akkoma 3.20 を新しく入れると、リレー用 Actor の `inbox` が `null` になり、`endpoints.sharedInbox` だけが残る。3.20 の移行処理が補うのは、移行のときにあった Actor だけである。個別の inbox だけを見ると、`Accept` すら届かない。
- Akkoma は、取り消された `Follow` と同じ `id` の `Follow` をもう一度受けても、フォローを作り直さない。
- GoToSocial は、サーバー用 Actor の inbox に届いた `Follow` を処理せずに捨てる。利用者ごとの送信設定（relay push）で投稿を送るので、フォローし返しは要らない。方式を相手の実装で分けないために、送ることは変えない。
- 対象のサーバー用 Actor はすべて `Application` で、個人の利用者の型と区別できる。
- Misskey は、`Accept` に埋め込まれた `Follow` の `actor` も読む。
- `id` で照合しないと、方式を変えた後に届いた古い `Undo` が、新しい参加を消す。

## 採らなかった案

- **個別の Actor をサーバーごとに作る**: 相手ごとに経路を分けられるが、参加の手順が相手ごとに変わり、登録する URL が 1 つで済まない。
- **nodeinfo でサーバーかどうかを確かめる**: 型に頼らずに済むが、`Follow` を送った Actor がサーバー用かどうかは分からない。
- **`Accept` を送る前から配送を始める**: 早く届くが、相手は認められる前の投稿を捨てる。

## 見直す条件

- サーバー用の Actor に `Application` 以外を使う実装に、対応する必要が出たとき（§3）。
- フォローし返しても Akkoma から投稿が届かないと、実機で分かったとき（§2）。
