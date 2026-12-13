#!/bin/sh
# Databases of the interoperability stack; relay is for the relay itself (stack.sh live). The two Mastodons create
# their own as the superuser.
set -eu
for name in misskey gts akkoma my relay; do
	psql -v ON_ERROR_STOP=1 -q -U postgres -c "CREATE ROLE $name LOGIN PASSWORD '$name'" -c "CREATE DATABASE $name OWNER $name"
done
# Akkoma's extensions need the superuser.
psql -v ON_ERROR_STOP=1 -q -U postgres -d akkoma -c 'CREATE EXTENSION citext' -c 'CREATE EXTENSION pg_trgm' -c 'CREATE EXTENSION "uuid-ossp"'
