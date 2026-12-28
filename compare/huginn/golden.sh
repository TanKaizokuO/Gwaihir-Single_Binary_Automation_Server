#!/usr/bin/env bash
# Runs every case through real Huginn and writes golden/. Needs `measure/p0.sh up`.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
source "$here/measure/images.env"

(cd "$here/testserver" && CGO_ENABLED=0 go build -o testserver .)
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT

# The test server runs beside Rails in the same container, on its loopback
# addresses, so the website cases make real HTTP requests. Results leave the
# container as a tar stream on standard output.
docker run --rm --name gwaihir-p0-golden --network gwaihir-p0-net \
  -v "$here:/compare:ro" \
  -e DATABASE_ADAPTER=mysql2 -e DATABASE_HOST=gwaihir-p0-mysql -e DATABASE_NAME=huginn \
  -e DATABASE_USERNAME=root -e DATABASE_PASSWORD=throwaway \
  -e IMPORT_DEFAULT_SCENARIO_FOR_ALL_USERS=false \
  -e CASES_DIR=/compare/cases -e GOLDEN_DIR=/tmp/golden \
  -e IMAGE_REF=ghcr.io/huginn/huginn-single-process -e IMAGE_DIGEST="$HUGINN_DIGEST" \
  -e HUGINN_VERSION="$HUGINN_VERSION" -e HUGINN_COMMIT="$HUGINN_COMMIT" \
  "ghcr.io/huginn/huginn-single-process@$HUGINN_DIGEST" \
  bash -c 'exec 3>&1 1>&2
           /compare/testserver/testserver -cases /compare/cases -log /tmp/requests.jsonl &
           source /scripts/setup_env
           bundle exec rails runner /compare/huginn/golden.rb
           tar -C /tmp/golden -cf - . >&3' | tar -C "$out" -xf -

test -f "$out/SOURCE.json"
rm -rf "$here/golden"
mkdir "$here/golden"
cp -r "$out/." "$here/golden/"
chmod -R u=rwX,go=rX "$here/golden"
