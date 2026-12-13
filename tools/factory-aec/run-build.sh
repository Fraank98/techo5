#!/bin/sh
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
mkdir -p "$root/bin/factory-aec"
docker run --rm --platform linux/amd64 \
    -v "$root/tools/factory-aec:/src:ro" \
    -v "$root/bin/factory-aec:/out" \
    -v /tmp/frankenasp-src/repo:/fasp:ro \
    -v cannoli-factory-root:/factory:ro \
    debian:bookworm-slim sh /src/build.sh
