#!/bin/sh
# Akkoma refuses a world-readable configuration, and its HTTP client trusts only the system store.
set -eu
install -D -m 0600 /config/akkoma.exs /etc/akkoma/config.exs
cp /certs/ca.pem /usr/local/share/ca-certificates/interop.crt
update-ca-certificates >/dev/null
/opt/akkoma/bin/pleroma_ctl migrate
exec /opt/akkoma/bin/pleroma start
