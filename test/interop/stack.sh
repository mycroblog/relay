#!/usr/bin/env bash
# Start or remove the servers of the interoperability tests (README.md).
#
#   ./stack.sh up     start every server and create the accounts; writes .state/env.json for the tests
#   ./stack.sh live       build the relay and run it as live.test, open to every server
#   ./stack.sh live-stop  stop it; its database stays until down
#   ./stack.sh logs       write every container's log to .state/logs
#   ./stack.sh down       remove the containers, the volumes, and .state
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
state="$here/.state"
export STATE_DIR="$state"

rand() { openssl rand -hex "$1"; }
say() { echo "stack: $*" >&2; }
die() { say "$*"; exit 1; }

compose() { docker compose --project-directory "$here/stack" -f "$here/stack/compose.yaml" -p relay-interop "$@"; }

load_secrets() {
	if [[ -f "$state/secrets" ]]; then
		set -a
		# shellcheck disable=SC1091
		source "$state/secrets"
		set +a
	else
		# Only so that compose.yaml parses when there is nothing to keep.
		export SECRET_A=x SECRET_B=x SECRET_KEK=x
	fi
}

make_certs() {
	local certs="$state/certs"
	mkdir -p "$certs"
	openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 30 -subj "/CN=relay interop CA" \
		-keyout "$certs/ca.key" -out "$certs/ca.pem" 2>/dev/null
	openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=relay.test" \
		-keyout "$certs/server.key" -out "$certs/server.csr" 2>/dev/null
	printf '%s\n' 'basicConstraints=critical,CA:FALSE' 'keyUsage=critical,digitalSignature' 'extendedKeyUsage=serverAuth' \
		'subjectAltName=DNS:mastodon.test,DNS:open.test,DNS:misskey.test,DNS:gts.test,DNS:akkoma.test,DNS:my.test,DNS:relay.test,DNS:rotate.test,DNS:samekey.test,DNS:live.test' \
		>"$certs/ext"
	openssl x509 -req -in "$certs/server.csr" -CA "$certs/ca.pem" -CAkey "$certs/ca.key" -CAcreateserial -days 30 \
		-extfile "$certs/ext" -out "$certs/server.pem" 2>/dev/null
	# Throwaway keys, read by containers that run as other users. The CA's key stays with us.
	chmod 0644 "$certs"/*
	chmod 0600 "$certs/ca.key"
}

# https HOST PATH [curl flags]: reach a server through the proxy, as the other servers do.
https() {
	local host="$1" path="$2"
	shift 2
	curl -fsS --cacert "$state/certs/ca.pem" --connect-to "$host:443:127.0.0.1:18643" "$@" "https://$host$path"
}

wait_ready() {
	say "waiting for $1"
	local i
	for i in $(seq 300); do
		https "$1" "$2" -o /dev/null 2>/dev/null && return 0
		sleep 1
	done
	die "https://$1$2 did not answer in $i s; see: $0 logs"
}

# mastodon SERVICE HOST: an administrator `poster`; prints its token.
mastodon_account() {
	compose exec -T "$1" bin/tootctl accounts create poster --email "poster@$2" --confirmed --approve --role Owner >/dev/null
	compose exec -T "$1" bin/rails runner '
		user = Account.find_local!("poster").user
		scopes = "profile read write follow"
		app = Doorkeeper::Application.create!(name: "interop", redirect_uri: "urn:ietf:wg:oauth:2.0:oob", scopes: scopes)
		puts "token=#{Doorkeeper::AccessToken.create!(application: app, resource_owner_id: user.id, scopes: scopes).plaintext_token}"
	' | sed -n 's/^token=//p'
}

up() {
	[[ -e "$state" ]] && die "already up (or left over); run: $0 down"
	for tool in docker openssl curl jq; do command -v "$tool" >/dev/null || die "$tool is missing"; done
	mkdir -p "$state"
	chmod 0755 "$state"
	make_certs
	(umask 077 && printf 'SECRET_A=%s\nSECRET_B=%s\nSECRET_KEK=%s\n' "$(rand 64)" "$(rand 16)" "$(openssl rand -base64 32)" >"$state/secrets")
	load_secrets
	say "starting the servers"
	compose up -d --build --quiet-pull

	wait_ready my.test /readyz
	wait_ready mastodon.test /health
	wait_ready open.test /health
	wait_ready gts.test /readyz
	wait_ready misskey.test /healthz
	wait_ready akkoma.test /api/v1/instance

	say "creating the accounts"
	local password misskey_admin misskey_poster app akkoma_token mastodon_token open_token
	password="Aa1!$(rand 16)"
	mastodon_token="$(mastodon_account mastodon mastodon.test)"
	open_token="$(mastodon_account open open.test)"
	[[ -n "$mastodon_token" && -n "$open_token" ]] || die "Mastodon issued no token"

	compose exec -T gotosocial /gotosocial/gotosocial admin account create --username poster --email poster@gts.test --password "$password" >/dev/null
	compose exec -T gotosocial /gotosocial/gotosocial admin account confirm --username poster >/dev/null
	compose exec -T gotosocial /gotosocial/gotosocial admin account promote --username poster >/dev/null
	# The promotion is read when the server starts.
	compose restart gotosocial >/dev/null 2>&1
	wait_ready gts.test /readyz

	printf '%s\n' "$password" | compose exec -T my my admin create -username poster -email poster@my.test >/dev/null

	# The first account is the administrator. A new Misskey federates with nobody until told otherwise.
	misskey() { https misskey.test "/api/$1" -X POST -H 'Content-Type: application/json' -d "$2"; }
	misskey_admin="$(misskey admin/accounts/create "$(jq -nc --arg p "$password" '{username: "root", password: $p}')" | jq -r .token)"
	misskey_poster="$(misskey admin/accounts/create "$(jq -nc --arg p "$password" --arg i "$misskey_admin" '{username: "poster", password: $p, i: $i}')" | jq -r .token)"
	misskey admin/update-meta "$(jq -nc --arg i "$misskey_admin" '{i: $i, federation: "all"}')" >/dev/null
	misskey admin/roles/update-default-policies "$(jq -nc --arg i "$misskey_admin" '{i: $i, policies: {rateLimitFactor: 0}}')" >/dev/null

	compose exec -T akkoma /opt/akkoma/bin/pleroma_ctl user new poster poster@akkoma.test --password "$password" --admin -y >/dev/null
	app="$(https akkoma.test /api/v1/apps -X POST -H 'Content-Type: application/json' \
		-d '{"client_name":"interop","redirect_uris":"urn:ietf:wg:oauth:2.0:oob","scopes":"read write follow"}')"
	akkoma_token="$(https akkoma.test /oauth/token -X POST -H 'Content-Type: application/json' -d "$(jq -nc --argjson a "$app" --arg p "$password" \
		'{grant_type: "password", client_id: $a.client_id, client_secret: $a.client_secret, username: "poster", password: $p, scope: "read write follow"}')" | jq -r .access_token)"

	(umask 077 && jq -n --arg password "$password" --arg mastodon "$mastodon_token" --arg open "$open_token" --arg misskey "$misskey_poster" \
		--arg misskey_admin "$misskey_admin" --arg akkoma "$akkoma_token" \
		'{password: $password, mastodon: $mastodon, open: $open, misskey: $misskey, misskey_admin: $misskey_admin, akkoma: $akkoma}' >"$state/env.json")
	say "ready: go test -tags interop ./test/interop/..."
}

live_name=relay-interop-live

# live builds the relay and runs it in a container on the stack's network as live.test, with its database in the
# stack's Postgres and its key in .state/live. Every server may join without approval.
live() {
	[[ -f "$state/env.json" ]] || die "the stack is not up: $0 up"
	docker rm -f "$live_name" >/dev/null 2>&1 || true
	mkdir -p "$state/live"
	[[ -f "$state/live/key.pem" ]] || openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$state/live/key.pem" 2>/dev/null
	chmod 644 "$state/live/key.pem"
	(cd "$here/../.." && CGO_ENABLED=0 go build -o "$state/live/relay" ./cmd/relay)
	local image
	image="$(docker inspect relay-interop-db-1 --format '{{.Config.Image}}')"
	local run=(docker run --user "$(id -u):$(id -g)" --network relay-interop_fed
		-e RELAY_HOST=live.test -e RELAY_DATABASE=postgres -e RELAY_DATABASE_URL=postgres://relay:relay@db:5432/relay
		-e RELAY_KEY_FILE=/live/key.pem -e RELAY_LISTEN=:8080 -e RELAY_ALLOW_PRIVATE_NETWORKS=true -e SSL_CERT_FILE=/certs/ca.pem
		-e RELAY_LOG_LEVEL="${RELAY_LOG_LEVEL:-info}"
		-v "$state/live:/live:ro" -v "$state/certs/ca.pem:/certs/ca.pem:ro" --entrypoint /live/relay)
	"${run[@]}" --rm "$image" schema apply
	compose exec -T db psql -v ON_ERROR_STOP=1 -q -U relay -d relay \
		-c "INSERT INTO participation_settings (id, join_mode) VALUES (1, 'open') ON CONFLICT (id) DO UPDATE SET join_mode = 'open'"
	"${run[@]}" -d --name "$live_name" --network-alias live "$image" serve >/dev/null
	say "live.test runs as the container $live_name: docker logs -f $live_name"
}

load_secrets
case "${1:-}" in
up) up ;;
live) live ;;
live-stop) docker rm -f "$live_name" >/dev/null ;;
logs)
	mkdir -p "$state/logs"
	for s in $(compose config --services); do compose logs --no-color --timestamps "$s" >"$state/logs/$s.log" 2>&1; done
	say "wrote $state/logs"
	;;
down)
	docker rm -f "$live_name" >/dev/null 2>&1 || true
	compose down -v --remove-orphans
	rm -rf "$state"
	;;
*) die "usage: $0 up | live | live-stop | logs | down" ;;
esac
