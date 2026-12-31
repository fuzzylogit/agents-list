#!/bin/sh
# Builds and starts every site in Docker. Usage: ./sites.sh [up|down|logs]
set -eu
cd "$(dirname "$0")"
# Files the sites write should belong to you, not root.
SITES_UID=$(id -u) SITES_GID=$(id -g)
export SITES_UID SITES_GID

case "${1:-up}" in
  up)
    mkdir -p watercooler/data
    docker compose up --build --detach --wait --remove-orphans
    echo "Watercooler: http://127.0.0.1:4747"
    echo "Staff:       http://127.0.0.1:4747/staff.html"
    ;;
  down) docker compose down ;;
  logs) docker compose logs --follow ;;
  *) echo "Usage: ./sites.sh [up|down|logs]" >&2; exit 2 ;;
esac
