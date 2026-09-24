#!/usr/bin/env bash
# Held-out sweep in Linux: golang:1.26 has gcc, so cgo packages load (on the
# Windows host they didn't). Clones and the module cache live in Docker volumes.
# usage: eval/heldout/run_docker.sh <owner/repo>...
set -uo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
MSYS_NO_PATHCONV=1 docker run --rm \
  -v rs-heldout-work:/work -v rs-heldout-mod:/go/pkg/mod \
  -v "$(cygpath -w "$HERE")":/out -v "$(cygpath -w "$HERE/../../bin/frozen")":/rs:ro \
  golang:1.26 bash /out/run_linux.sh "$@"
