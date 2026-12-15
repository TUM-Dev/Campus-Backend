#!/bin/sh
set -eu

# Run on the Docker host. A missing file must never become a directory bind.
dir=$(dirname "$0")
if [ -f /root/credentials/firebase-remote-config.json ]; then
  set -- -f "$dir/docker-compose.firebase.yml" "$@"
fi
exec docker compose -f "$dir/docker-compose.yml" "$@"
