#!/bin/bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
. "$ROOT/scripts/local-limits.sh"

# The lint's build cache is this checkout's own and stays between runs: lint
# builds without -trimpath, so its archives name this checkout and must not
# reach the shared cache (#2737), but an empty one recompiles everything,
# SQLCipher included, on every run (#3432; kept, a lint costs a fifth of the
# CPU). Go itself trims only entries unused for five days, so it grows by gigabytes a
# day (scripts/trim-lint-caches.sh takes those unused for one), and the directory
# goes with the worktree: session cleanup takes a .build for a cache, any other
# ignored name for unsaved work that keeps the worktree. Concurrent or interrupted lints are safe in it: go
# writes an entry under its content hash and checks it when it reads it.
cache_dir="$ROOT/.build/go-lint"
mkdir -p "$cache_dir"

# Most of a lint's CPU was the garbage collector's: collect less often, up to
# a memory limit (without one the heap grew to 14 GB). A caller's value wins.
export GOGC="${GOGC:-400}" GOMEMLIMIT="${GOMEMLIMIT:-6GiB}"

# An empty GOFLAGS falls back to the user's Go config. Explicitly turn off
# trimpath after any flags supplied by the caller.
export GOCACHE="$cache_dir" GOFLAGS="${GOFLAGS:+$GOFLAGS }-trimpath=false"
exec golangci-lint run "$@"
