# リレーの運営者の方へ

## 1. 用意するもの

- **名前**。`relay.example.com` のようなホスト名。参加サーバーはこの名前でリレーを見分けるので、**後から変えられません。** 最初の名前を DB に残し、違う名前では起動しません。
- **秘密鍵**。2048 ビット以上の RSA を PEM で。鍵が変わると、参加サーバーはリレーを拒みます。控えを取り、変えるときは必ず[下の手順](#8-鍵を替える)で行ってください。
- リレーの前に置く、443 番ポートの **HTTPS**。リレー自身は HTTP を話します。TLS を終える側は、`Host` ヘッダーと本文を変えずに渡してください。署名が両方を対象にしているためです。
- **DB**。1 プロセスなら SQLite、それ以外は PostgreSQL。
- 任意のサーバーの 443 番ポートへの、外向きの HTTPS。

## 2. Docker で始める

[`examples/docker`](../../examples/docker) の例は、そのまま動きます。

```sh
cp .env.example .env                                   # リレーの名前を書く
docker compose up -d                                   # SQLite
docker compose -f compose.postgres.yaml up -d          # または PostgreSQL
```

証明書は Caddy が取り、鍵は最初の 1 回だけ、ボリューム `key` の中に作ります。すぐに控えを取ってください。

```sh
docker compose run --rm --no-deps --entrypoint cat key /key/relay.pem > relay-key-backup.pem
```

### バイナリで動かす

[リリース](https://github.com/mycroblog/relay/releases)に、Linux と macOS のバイナリがあります。

```sh
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out relay.pem && chmod 600 relay.pem
export RELAY_HOST=relay.example.com RELAY_DATABASE=sqlite RELAY_DATABASE_URL=/var/lib/relay/relay.db RELAY_KEY_FILE=/etc/relay/relay.pem
relay schema apply
relay serve
```

## 3. 運営者になる

`RELAY_ADMIN_ENROLL=true` で 1 度起動します。1 時間・1 回だけ使える URL がログに出るので、開いてパスキーを登録してください。終わったら `false` に戻します。`true` の間は、起動のたびに新しい URL がログに出ます。

ログインは `https://<リレー>/admin` です。次のことができます。

- 参加したいサーバーを承認する、断る。既定は承認制で、誰でも参加できるようにも変えられます。
- 流すものを決める。ハッシュタグと言語で、流すもの・流さないものを、リレー全体とサーバーごとに設定できます。
- ドメインをブロックする。サブドメインにも、参加サーバーにも、投稿の作者にも効きます。
- サーバーごとの配送の状況を見る。止める、再開する。
- ほかの運営者を招待する。API トークンを発行する。

手持ちの OpenID Connect のプロバイダーでもログインできます。`RELAY_OIDC_` の変数を設定し、パスキーでログインした後に、アカウントを結び付けてください。

同じことは、画面で発行したトークンを使って、端末からもできます。

```sh
export RELAY_ADMIN_URL=https://relay.example.com RELAY_ADMIN_TOKEN=...
relay admin participants -approval pending
relay admin approve social.example
relay admin help
```

## 4. 設定

起動に要るものは、環境変数から読みます。誤りや、知らない `RELAY_` の名前があれば起動せず、すべてをまとめて知らせます。それ以外は、管理画面で設定します。

| 変数 | 既定 | |
| --- | --- | --- |
| `RELAY_HOST` | 必須 | リレーの名前 |
| `RELAY_DATABASE` | 必須 | `sqlite` か `postgres` |
| `RELAY_DATABASE_URL` | 必須 | SQLite のファイルのパスか、`postgres://...` |
| `RELAY_DATABASE_MAX_CONNECTIONS` | `16` | PostgreSQL だけ。1 プロセスが同時に使う接続の数 |
| `RELAY_KEY_SOURCE` | `file` | `file`、`env`、`gcp-secret-manager`、`aws-secrets-manager` |
| `RELAY_KEY_FILE` | | `file` のとき、PEM のファイルのパス |
| `RELAY_KEY_PEM` | | `env` のとき、PEM そのもの |
| `RELAY_KEY_SECRET` | | Secret Manager のとき、`projects/P/secrets/S/versions/V` か、ARN・名前 |
| `RELAY_KEY_WRAP_KEY` | | `relay keys wrap` で鍵を包んだ、Cloud KMS か AWS KMS の鍵 |
| `RELAY_KEY_WRAPPED` | | `env` のとき、包んだ鍵そのもの |
| `RELAY_ROLES` | `all` | プロセスの役割。`intake`、`delivery`、`admin` をコンマで区切る |
| `RELAY_LISTEN` | `:8080` | 待ち受けるアドレス |
| `RELAY_CONTACT` | | 公開のページに出す連絡先 |
| `RELAY_ADMIN_ENROLL` | `false` | 運営者になるための URL をログに出す |
| `RELAY_OIDC_ISSUER`、`_CLIENT_ID`、`_CLIENT_SECRET` | | OpenID Connect のプロバイダー |
| `RELAY_SHUTDOWN_TIMEOUT` | `25s` | 止まるまでの時間の上限。実行環境の側には、これより少し長く待たせる |
| `RELAY_LOG_LEVEL` | `info` | `debug`、`info`、`warn`、`error` |

`RELAY_ALLOW_PRIVATE_NETWORKS` は試験のためのものです。設定しないでください。

ブローカーの設定は [6 章](#6-ブローカー)にあります。

## 5. 動かす場所

| | 知っておくこと |
| --- | --- |
| 1 台のマシン | `RELAY_ROLES=all` の 1 プロセス。SQLite は手元のディスクに置き、同時に開けるのは 1 プロセスだけです |
| 複数のプロセス | PostgreSQL を使います。いくつでも動かせます。仕事は自動で分け合うので、調整は要りません |
| Kubernetes、Amazon ECS | 新しい版が起動する前に、`relay schema apply` をジョブとして実行します。`/livez` はプロセスを再起動すべきか、`/readyz` はリクエストを送ってよいかを示します。止めるときは、`RELAY_SHUTDOWN_TIMEOUT` より少し長く待たせます |
| Google Cloud Run | 設定で変えない限り、CPU はリクエストの間しか使えません。`delivery` の役割を、CPU を常に割り当てた最小 1 インスタンスのサービスで動かすか、[Pub/Sub に配送を始めさせます](#pubsub-に配送を始めさせる) |

### 大きさの目安

1 秒あたりの配送の数は「1 秒に受け付ける投稿 × 参加サーバーの数」です。たとえば、毎秒 2 件の投稿を 500 台に配ると、毎秒 1,000 件になります。

- **CPU**: 毎秒 1,000 件の配送に、リレーの CPU を 1 つ。混む時間に備えて、その 2 倍を用意してください。足りなくなったら、CPU かプロセスを足します。
- **PostgreSQL の接続**: 1 プロセスが最大 16 本を使います。`RELAY_DATABASE_MAX_CONNECTIONS` で変えられます。`RELAY_WAKE=postgres`（既定）なら、知らせを待つために、これとは別に 1 本使います。プロセスの数を掛けた合計が、PostgreSQL の `max_connections` に収まるようにしてください。
- **開けるファイルの数**: 参加サーバーへの接続を保つので、参加サーバーの数より十分に多く許してください（`ulimit -n`）。
- **1 台の相手への速さ**: 同時に送るのは 8 件までです。答えるまでに 200 ms かかる相手には、毎秒 40 件が上限です。

1 台のマシンの中で測った値を基にしています。測定の条件と結果は [project/measurements](../../project/measurements/README.md) にあります。SQLite の能力は測っていません。

役割を分けるときは、`/inbox`、`/actor`、`/followers`、`/following`、`/outbox`、`/.well-known/*`、`/nodeinfo/*` を `intake` に、残りを `admin` に送ります。

## 6. ブローカー

多くのリレーは、PostgreSQL だけで足ります。次の部分を、それぞれ別にブローカーへ任せられます。

| 変数 | 値 | 変わること |
| --- | --- | --- |
| `RELAY_LOG` | `database`、`nats` | 配り終えるまで投稿を置く場所 |
| `RELAY_LOG_CACHE` | `none`、`valkey` | DB からの読み取りを減らす |
| `RELAY_INLET` | `none`、`pubsub`、`aws` | 一度に大量に届いた投稿を、DB の手前で受ける |
| `RELAY_WAKE` | SQLite では `process`、PostgreSQL では `postgres`。ほかに `nats`、`valkey`、`pubsub`、`aws` | 仕事があることをプロセスが知らせ合う方法 |
| `RELAY_LIMITS` | `database`、`valkey` | リクエストの制限をプロセスの間で共有する方法 |

| ブローカー | 設定 |
| --- | --- |
| 共通 | `RELAY_BROKER_NAME`（既定は `relay`）で、ブローカーに作るすべての名前が始まる |
| NATS（JetStream） | `RELAY_NATS_URL`、`RELAY_NATS_CREDENTIALS`（ファイル）、`RELAY_NATS_REPLICAS`（既定は `3`）。複製が 1 つのときは、NATS のサーバーに `sync_interval: always` を設定しないと、落ちたときに投稿を失う。`RELAY_LOG=nats` では、NATS のサーバーの `max_payload` を `2MB` に上げる。既定の 1 MB では最大の投稿が入らないので、リレーは起動しない |
| Valkey | `RELAY_VALKEY_URL`。`redis://` か `rediss://` |
| Pub/Sub | `RELAY_PUBSUB_PROJECT`。受け口に使うなら `RELAY_PUBSUB_REGION` も。認証は、ほかの Google のクライアントと同じ |
| SNS と SQS | AWS SDK の環境変数か、タスクのロール |

最初に起動する前と、これらの設定を変えた後に、`relay broker apply` を実行して、ストリーム・トピック・キューを作ります。`serve` は、あるかどうかを確かめるだけです。ほかにプロセスごとの購読かキューを、起動のときに作り、終わるときに消すので、その権限も要ります。

### 制限の共有に Valkey を使うとき

1 台の相手へ同時に送るのは、リレー全体で 8 件までです。`RELAY_LIMITS=database` では、この 8 件を `delivery` の役割のプロセスの数で割り、それぞれの枠にします。4 プロセスなら 2 件ずつです。署名を確かめる鍵を取りに行く頻度も、`intake` の役割のプロセスの数で割ります。`RELAY_LIMITS=valkey` では、割らずに 1 つの枠を全プロセスで使います。

- **数プロセスまで**: `database` で足ります。
- **`delivery` が 8 プロセスを超えるとき**: `valkey` にしてください。1 プロセスの枠は 1 件より小さくできないので、`database` では、相手への同時の送信が合計 8 件を超えます。
- **答えの遅い相手への配送がたまるとき**: プロセスが少なくても、`valkey` で良くなることがあります。仕事が偏ったプロセスも、8 件の枠をすべて使えます。

Valkey が止まっても、配送は少ない同時送信で続きます。ただし、まだ鍵を持っていない相手からの投稿は、Valkey が戻るまで受け付けません。送り手のサーバーが後で送り直します。

### Pub/Sub に配送を始めさせる

リクエストの外で CPU を使えない Cloud Run のための設定です。`RELAY_WAKE=pubsub` と、次の変数を設定します。

| 変数 | |
| --- | --- |
| `RELAY_PUSH_URL` | `delivery` の役割を持つサービスの `https://` のアドレス。パスは付けない |
| `RELAY_PUSH_SERVICE_ACCOUNT` | Pub/Sub と Cloud Scheduler が呼ぶときのサービスアカウント |
| `RELAY_PUSH_AUDIENCE` | トークンの宛先。既定は `RELAY_PUSH_URL` |

`relay broker apply` を実行し、サービスのリクエストの制限時間を 10 分にし、Cloud Scheduler から 1 分ごとに、同じアカウントと宛先の OIDC トークンを付けて `POST <RELAY_PUSH_URL>/push/patrol` を呼んでください。ほかの誰も配送を始められません。呼び出しのたびに、トークンの署名・宛先・アカウントを確かめます。

### 切り替える

まだ届けていないものを失わずに、`RELAY_LOG` を変える、または SQLite から PostgreSQL へ移る手順です。

1. すべてのプロセスを止めます。その間に届かなかったものは、送り手のサーバーが後で送り直します。
2. 新しい設定を環境変数に入れて、次を実行します。
   - SQLite から PostgreSQL へ: `relay schema apply` の後に `relay database copy /path/to/relay.db`
   - 別のログへ: NATS なら `relay broker apply` の後に、`relay log move`。新しいログを前にも使っていたなら、`-replace` で中身を捨てられます。
3. 新しい設定でプロセスを起動します。

どちらのコマンドも、リレーのプロセスが動いていれば断ります。SQLite のファイルはそのまま残り、元のログは空になります。

`RELAY_INLET` を変える、またはやめるときは、先に `intake` の役割のプロセスを止め、キューが空になるまで `delivery` を動かしてから、切り替えます。

## 7. 更新する

1. リリースの説明を読みます。
2. 新しい版の `relay schema apply` を実行します。例の構成では自動で行います。前の版のプロセスは、新しいスキーマでも動き続けます。データを失う変更は、`-allow-destructive` を付けない限り断ります。要るときは、リリースの説明に書きます。
3. プロセスを入れ替えます。複数あれば 1 つずつ替えられます。止めるよう言われたプロセスは、送っている途中のものを終えてから止まります。

```sh
docker compose pull && docker compose up -d
```

## 8. 鍵を替える

鍵をその場で差し替えてはいけません。Misskey は古い鍵を何時間も覚えていて、すべてを拒みます。

1. 新しい鍵を作り、**両方**を、新しいものを先にして、同じファイルか secret に置きます。`cat new.pem old.pem > relay.pem`
2. リレーを再起動します。新しい鍵を、古い鍵で署名してすべてのサーバーに知らせ、受け取ったサーバーから順に切り替えます。
3. 進み具合は `relay admin keys` で分かります。終わったら、古い鍵をファイルから消して再起動します。

いつまでも応答しないサーバーがあれば、`relay admin keys end-rotation` で打ち切れます。

## 9. 控えを取るもの

- **秘密鍵**。失うと、リレーを続けられません。
- **DB**。参加サーバー、設定、ブロックが入っています。SQLite は、`sqlite3 relay.db ".backup copy.db"` を使うか、リレーを止めてから写してください。動いている間にファイルだけを写すと、壊れていることがあります。

鍵があっても DB がなければ、すべてのサーバーにリレーを登録し直してもらうことになります。

古い DB の控えに戻すと、いくつかの投稿が 2 度届くことがあります。受け手のサーバーは、持っているものを捨てます。

## 10. 見守る

`/livez` はプロセスが動いている間、`/readyz` はリクエストを受けられる間、成功を返します。ログは標準エラー出力に JSON で出し、投稿の本文と秘密は書きません。

`OTEL_EXPORTER_OTLP_ENDPOINT` を設定すると、計測値とトレースを OTLP（HTTP）で送ります。ほかの `OTEL_` の変数も、標準のとおりに効きます。

| 計測値 | 分かること |
| --- | --- |
| `relay.intake.activities` | 受け取ったものと、捨てたもの。理由の別 |
| `relay.delivery.sends` | 送ったもの。形と結果の別 |
| `relay.delivery.lag` | 最も遅れている組が、まだ読んでいない記録の数。**増え続けるなら、プロセスを増やす** |
| `relay.delivery.detached` | 遅い・止まっている・一時停止などで、別に追いかけているサーバーの数 |
| `relay.delivery.given_up` | 諦めた配送。理由の別 |
| `relay.inlet.delay` | 記録が受け口にとどまった時間 |
| `relay.signature.verify.duration`、`relay.signature.sign.duration` | 署名にかかった時間 |

サーバーごとの状況は、計測値ではなく、管理画面と `relay admin participant <ホスト>` で見られます。

### よくあること

| | |
| --- | --- |
| 一部の投稿だけ「失敗し続けた」と出る | そのサーバーが、その投稿にだけエラーを返しています。5 分から 20 分の間に何度か試して諦め、応答を見せます |
| サーバーへの配送が一時停止になった | 新しい投稿を 50 件続けて断られました。たいていは、相手がリレーの登録を失っています。相手の管理者に登録し直してもらってから、再開してください |
| `/inbox` が `503` を返す | DB が応答しないか、ログが設定した大きさに達しています。相手のサーバーは後で送り直します |

## 11. リレーが保存するもの

投稿は、すべてのサーバーに届くまで、既定では最長 3 日だけ保存します。公開のページ `https://<リレー>/` が、今の設定から、保存するものと期間をすべて示します。[届かないもの](participants.md#4-届かないもの)も読んでください。
