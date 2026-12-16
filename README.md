# relay

An ActivityPub relay: it passes the public posts of the servers that take part on to each other. It works with Mastodon, Misskey, Akkoma, GoToSocial and `my`, and gives each the form that it accepts.

- A post that the relay answered `202` for is delivered, or given up with a reason that the operator can see. It is not lost when a process, or the database or broker that it was talking to, stops.
- What an author did arrives in the order in which the relay took it.
- A server that is slow or down does not hold the others up, and gets what it missed once it is back.
- It runs on one machine with SQLite, and grows to many processes with PostgreSQL and, if you want them, NATS, Valkey, Google Cloud Pub/Sub or Amazon SNS and SQS.

## Start

With Docker, on a machine that the name of your relay leads to:

```sh
git clone https://github.com/mycroblog/relay.git
cd relay/examples/docker
cp .env.example .env     # write the name of your relay in it
docker compose up -d
docker compose logs relay | grep enroll     # the URL with which you become the operator
```

## Documents

| | English | 日本語 |
| --- | --- | --- |
| For operators of a relay | [docs/en/operators.md](docs/en/operators.md) | [docs/ja/operators.md](docs/ja/operators.md) |
| For servers that take part | [docs/en/participants.md](docs/en/participants.md) | [docs/ja/participants.md](docs/ja/participants.md) |
| To publish a version | [docs/en/release.md](docs/en/release.md) | [docs/ja/release.md](docs/ja/release.md) |

The requirements, the decisions and the design are in [project/](project/) (in Japanese).

## Develop

[Task](https://taskfile.dev) runs everything: `task check` is what CI checks, and `task --list` shows the rest. It needs Go, Bun and Docker, in the versions of `.tool-versions`.

## License

[AGPL-3.0-only](LICENSE). Whoever runs a changed relay for others gives them its source.
