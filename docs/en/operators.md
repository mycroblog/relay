# For operators of a relay

## 1. What you need

- **A name**, such as `relay.example.com`. The servers that take part know the relay by it: **it can never change.** The relay keeps the first one in its database and does not start with another.
- **A private key**, RSA of 2048 bits or more, in PEM. With another key the servers refuse the relay. Keep a copy of it, and change it only [as described below](#8-changing-the-key).
- **HTTPS** on port 443 in front of the relay, which itself speaks HTTP. Whatever ends TLS has to pass the `Host` header and the body on unchanged: signatures cover both.
- **A database**: SQLite for one process, or PostgreSQL.
- Outbound HTTPS to port 443 of any server.

## 2. Starting with Docker

The examples in [`examples/docker`](../../examples/docker) run as they are.

```sh
cp .env.example .env                                   # write the name of your relay in it
docker compose up -d                                   # SQLite
docker compose -f compose.postgres.yaml up -d          # or PostgreSQL
```

Caddy gets the certificate, and the key is made the first time, in the volume `key`. Copy it out at once:

```sh
docker compose run --rm --no-deps --entrypoint cat key /key/relay.pem > relay-key-backup.pem
```

### A binary instead

The [releases](https://github.com/mycroblog/relay/releases) have binaries for Linux and macOS.

```sh
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out relay.pem && chmod 600 relay.pem
export RELAY_HOST=relay.example.com RELAY_DATABASE=sqlite RELAY_DATABASE_URL=/var/lib/relay/relay.db RELAY_KEY_FILE=/etc/relay/relay.pem
relay schema apply
relay serve
```

## 3. Becoming the operator

Start the relay once with `RELAY_ADMIN_ENROLL=true`. Its log has a URL that works once, for an hour. Open it and register a passkey. Set the variable back to `false` afterwards; every start with it writes a new URL.

You log in at `https://<your relay>/admin`. There you

- approve or refuse servers that want to take part. By default each needs your approval; you can open the relay to everyone.
- set what the relay passes on: hashtags and languages to take or to leave out, for all or for one server.
- block domains. A block holds for the subdomains too, and for authors as well as for servers that take part.
- see how the delivery to each server fares, and pause or resume it.
- invite other operators, and issue API tokens.

Operators can also log in by your own OpenID Connect provider: set the `RELAY_OIDC_` variables, and link the account after you logged in by passkey.

The same from a terminal, with a token that you issued in the screen:

```sh
export RELAY_ADMIN_URL=https://relay.example.com RELAY_ADMIN_TOKEN=...
relay admin participants -approval pending
relay admin approve social.example
relay admin help
```

## 4. Settings

A process reads what it needs to start from the environment. A mistake, or a `RELAY_` name that it does not know, keeps it from starting, and it reports all of them at once. Everything else is set in the admin screen.

| Variable | Default | |
| --- | --- | --- |
| `RELAY_HOST` | required | The name of the relay |
| `RELAY_DATABASE` | required | `sqlite` or `postgres` |
| `RELAY_DATABASE_URL` | required | The path of the SQLite file, or `postgres://...` |
| `RELAY_DATABASE_MAX_CONNECTIONS` | `16` | PostgreSQL only. How many connections a process uses at once |
| `RELAY_KEY_SOURCE` | `file` | `file`, `env`, `gcp-secret-manager` or `aws-secrets-manager` |
| `RELAY_KEY_FILE` | | The path of the PEM file, with `file` |
| `RELAY_KEY_PEM` | | The PEM itself, with `env` |
| `RELAY_KEY_SECRET` | | `projects/P/secrets/S/versions/V`, or the ARN or name, with a secret manager |
| `RELAY_KEY_WRAP_KEY` | | The key of Cloud KMS or AWS KMS with which the key was wrapped by `relay keys wrap` |
| `RELAY_KEY_WRAPPED` | | The wrapped key itself, with `env` |
| `RELAY_ROLES` | `all` | What the process does: `intake`, `delivery`, `admin`, separated by commas |
| `RELAY_LISTEN` | `:8080` | Where it listens |
| `RELAY_CONTACT` | | How to reach you, on the public page |
| `RELAY_ADMIN_ENROLL` | `false` | Writes a URL to become an operator to the log |
| `RELAY_OIDC_ISSUER`, `_CLIENT_ID`, `_CLIENT_SECRET` | | Your OpenID Connect provider |
| `RELAY_SHUTDOWN_TIMEOUT` | `25s` | How long it may take to stop; give your platform a little more |
| `RELAY_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

`RELAY_ALLOW_PRIVATE_NETWORKS` is for tests: never set it.

The settings for brokers are in [chapter 6](#6-brokers).

## 5. Where it runs

| | What to know |
| --- | --- |
| One machine | One process with `RELAY_ROLES=all`. SQLite needs a local disk; one process at a time may open it |
| Several processes | PostgreSQL. Run as many as you like; each takes a part of the work, and they need no coordination |
| Kubernetes, Amazon ECS | Run `relay schema apply` before a new version starts, as a job. `/livez` tells whether to restart a process, and `/readyz` whether to send it requests. Give it `RELAY_SHUTDOWN_TIMEOUT` and a little more to stop |
| Google Cloud Run | CPU is there only during a request, unless the service is set to keep it. Either run the role `delivery` in a service with CPU always allocated and at least one instance, or let Pub/Sub start the delivery: [push](#pubsub-that-starts-the-delivery) |

### How large

The deliveries a second are the posts taken a second times the participants: 2 posts a second to 500 servers make 1,000.

- **CPU**: one CPU of the relay for 1,000 deliveries a second. Have twice that, for the busy hours. When it is not enough, add CPUs or processes.
- **Connections of PostgreSQL**: a process uses up to 16. `RELAY_DATABASE_MAX_CONNECTIONS` changes it. With `RELAY_WAKE=postgres` (the default) it uses one more, to wait for wake-ups. Keep the total of all processes within the `max_connections` of PostgreSQL.
- **Open files**: the relay keeps connections to the participants. Allow well more than there are participants (`ulimit -n`).
- **To one participant**: up to 8 deliveries go at once. One that takes 200 ms to answer gets at most 40 a second.

These come from measurements within one machine; [project/measurements](../../project/measurements/README.md) has them, with the conditions (in Japanese). SQLite was not measured.

With separate roles, send `/inbox`, `/actor`, `/followers`, `/following`, `/outbox`, `/.well-known/*` and `/nodeinfo/*` to `intake`, and the rest to `admin`.

## 6. Brokers

PostgreSQL alone is enough for most relays. Each part can be given to a broker by itself:

| Variable | Values | What it changes |
| --- | --- | --- |
| `RELAY_LOG` | `database`, `nats` | Where the posts are kept until they are delivered |
| `RELAY_LOG_CACHE` | `none`, `valkey` | Takes reads off the database |
| `RELAY_INLET` | `none`, `pubsub`, `aws` | Takes bursts of incoming posts in before the database |
| `RELAY_WAKE` | `process` with SQLite, `postgres` with PostgreSQL; `nats`, `valkey`, `pubsub`, `aws` | How processes tell each other that there is work |
| `RELAY_LIMITS` | `database`, `valkey` | How processes share the limits of requests |

| Broker | Settings |
| --- | --- |
| All | `RELAY_BROKER_NAME` (`relay`) starts the names of everything that the relay has there |
| NATS with JetStream | `RELAY_NATS_URL`, `RELAY_NATS_CREDENTIALS` (a file), `RELAY_NATS_REPLICAS` (`3`). With one replica, set `sync_interval: always` on the server, or a crash loses posts. With `RELAY_LOG=nats`, raise `max_payload` on the server to `2MB`: the largest post does not fit in the default of 1 MB, and the relay does not start |
| Valkey | `RELAY_VALKEY_URL`, `redis://` or `rediss://` |
| Pub/Sub | `RELAY_PUBSUB_PROJECT`, and `RELAY_PUBSUB_REGION` for the inlet. Credentials as of every Google client |
| SNS and SQS | The variables of the AWS SDK, or the role of the task |

Run `relay broker apply` before the first start and after a change of these: it makes the streams, topics and queues. `serve` only checks them. A process also makes a subscription or a queue of its own when it starts, and removes it when it stops, so it needs the rights for that.

### When to share the limits in Valkey

The whole relay sends at most 8 posts to one participant at once. With `RELAY_LIMITS=database`, these 8 are divided by the number of processes with the role `delivery`: with 4 processes, each has 2. How often the keys of signatures are fetched is divided in the same way, by the processes with the role `intake`. With `RELAY_LIMITS=valkey` nothing is divided: every process takes from the same allowance.

- **A few processes**: `database` is enough.
- **More than 8 processes with `delivery`**: use `valkey`. A process cannot have less than 1, so with `database` a participant would get more than 8 at once.
- **Posts pile up for a participant that answers slowly**: `valkey` may help even with few processes. A process that has most of the work can then use all 8.

When Valkey is down, the delivery goes on with fewer at once. Posts from a server whose key the relay does not have yet are not taken until Valkey is back; that server sends them again later.

### Pub/Sub that starts the delivery

For Cloud Run without CPU between requests. Give `RELAY_WAKE=pubsub` and:

| Variable | |
| --- | --- |
| `RELAY_PUSH_URL` | The `https://` address of the service with the role `delivery`, without a path |
| `RELAY_PUSH_SERVICE_ACCOUNT` | The service account as which Pub/Sub and Cloud Scheduler call |
| `RELAY_PUSH_AUDIENCE` | For which the tokens are; `RELAY_PUSH_URL` by default |

Run `relay broker apply`, let a request take up to 10 minutes, and have Cloud Scheduler call `POST <RELAY_PUSH_URL>/push/patrol` every minute with an OIDC token of that account and audience. Nobody else can start the delivery: the relay checks the signature, the audience and the account of every call.

### Switching

To change `RELAY_LOG`, or to move from SQLite to PostgreSQL, without losing what is not delivered yet:

1. Stop every process. Servers send again later what they could not deliver meanwhile.
2. With the new settings in the environment:
   - from SQLite to PostgreSQL: `relay schema apply`, then `relay database copy /path/to/relay.db`.
   - to another log: `relay broker apply` for NATS, then `relay log move`. If the new log was used before, `-replace` drops what it holds.
3. Start the processes with the new settings.

Both commands refuse to run while a process of the relay runs. The SQLite file stays as it was; the old log is emptied.

To change or stop using `RELAY_INLET`, stop the processes with the role `intake` first, leave `delivery` running until the queue is empty, and then switch.

## 7. Updating

1. Read the notes of the release.
2. Run `relay schema apply` of the new version. The examples do so by themselves. The processes of the version before go on working with the new schema. A change that loses data is refused unless you give `-allow-destructive`; the notes tell when that is needed.
3. Replace the processes, one by one if you have several. A process that is told to stop finishes what it is sending.

```sh
docker compose pull && docker compose up -d
```

## 8. Changing the key

Never swap the key in place: Misskey keeps the old one for hours and would refuse everything.

1. Make a new key, and put **both** in the same file or secret, the new one first: `cat new.pem old.pem > relay.pem`.
2. Restart the relay. It tells every server of the new key, signed with the old one, and switches each once it took it.
3. `relay admin keys` shows how far it is. When it is done, remove the old key from the file and restart.

If a server never answers, `relay admin keys end-rotation` ends the change without it.

## 9. What to copy

- **The private key.** Without it the relay is lost.
- **The database.** It has the servers that take part, the settings and the blocks. For SQLite, use `sqlite3 relay.db ".backup copy.db"` or stop the relay; a copy of the file alone can be broken.

With the key and without the database, every server has to register the relay again.

When you restore an older copy of the database, servers may get a few posts twice; they drop what they have already.

## 10. Watching

`/livez` answers while the process runs and `/readyz` while it takes requests. Logs are JSON on the standard error output, without the text of posts and without secrets.

Set `OTEL_EXPORTER_OTLP_ENDPOINT` to send metrics and traces by OTLP over HTTP. The other `OTEL_` variables work as everywhere.

| Metric | What it tells |
| --- | --- |
| `relay.intake.activities` | What was taken in, and what was dropped, with the reason |
| `relay.delivery.sends` | What was sent, by form and outcome |
| `relay.delivery.lag` | How many records the group furthest behind has yet to read. **If it keeps growing, add processes** |
| `relay.delivery.detached` | How many servers are behind on their own: slow, down or paused |
| `relay.delivery.given_up` | Deliveries given up, with the reason |
| `relay.inlet.delay` | How long records stay in the inlet |
| `relay.signature.verify.duration`, `relay.signature.sign.duration` | What signatures cost |

How each server fares is in the admin screen and in `relay admin participant <host>`, not in the metrics.

### What you may see

| | |
| --- | --- |
| A server "kept failing" on some posts | It answers an error to these while others go through. The relay tries again for five to twenty minutes, then gives them up and shows the answer |
| The delivery to a server was paused | It refused 50 new posts in a row: most likely it does not know the relay any more. Ask its administrator to register the relay again, then resume |
| `503` on `/inbox` | The database does not answer, or the log reached the size that you set. Servers send again later |

## 11. What the relay keeps

Posts are kept only until every server has them, for three days at most by default. The public page at `https://<your relay>/` tells everything that is kept, and for how long, from the settings in force. See also [what does not arrive](participants.md#4-what-does-not-arrive).
