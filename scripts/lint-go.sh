#!/bin/bash
set -euo pipefail

# Each lint run owns its cache. A concurrent build can keep using its own cache
# while this one is removed, and the next lint starts with a fresh directory.
cache_dir=$(mktemp -d "${TMPDIR:-/tmp}/watchtower-go-lint.XXXXXXXX")
trap 'rm -rf -- "$cache_dir"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# Most of a lint's CPU was the garbage collector's: collect less often, up to
# a memory limit (without one the heap grew to 14 GB). A caller's value wins.
export GOGC="${GOGC:-400}" GOMEMLIMIT="${GOMEMLIMIT:-6GiB}"

# An empty GOFLAGS falls back to the user's Go config. Explicitly turn off
# trimpath after any flags supplied by the caller.
GOCACHE="$cache_dir" GOFLAGS="${GOFLAGS:+$GOFLAGS }-trimpath=false" golangci-lint run "$@"
