#!/bin/bash
# Trims the Go lint caches (.build/go-lint, see lint-go.sh) of every checkout of
# this repository: the main one and all its worktrees. Meant to run a few times
# a day, by hand or from an automation (#3685): each lint of changed code adds
# up to gigabytes, and go itself drops only what was unused for five days.
#
# It removes cache entries (`<hash>-a` and `<hash>-d` in the two-hex-digit
# folders; a `-d` is a directory for a cached executable) unused for over a day, by their own time, which go
# refreshes when it uses them; everything else stays. A checkout with a
# golangci-lint running in it is skipped until the next run. An interrupted run
# leaves a valid cache: the next one goes on where it stopped.
#
# Usage: scripts/trim-lint-caches.sh [--dry-run]
# macOS only: it finds the running lints with pgrep and lsof.
set -euo pipefail

# An automation's PATH may lack lsof's folder.
PATH="$PATH:/usr/bin:/usr/sbin"
ROOT="$(cd "$(dirname "$0")/.." && pwd -P)"
DRY_RUN=0
case "${1:-}" in
"") ;;
--dry-run) DRY_RUN=1 ;;
*)
    echo "usage: $0 [--dry-run]" >&2
    exit 2
    ;;
esac

# lint_dirs: the working folder of every running golangci-lint, one per line.
# Fails unless it can name the folder of every one of them.
lint_dirs() {
    local pids dirs
    # pgrep exits 1 when nothing matched, more on an error.
    pids=$(pgrep -U "$(id -u)" -x golangci-lint) || { [ $? -eq 1 ] && return 0 || return 1; }
    dirs=$(lsof -a -d cwd -Fn -p "$(paste -sd, - <<<"$pids")" 2>/dev/null | sed -n 's/^n//p') || true
    [ "$(grep -c . <<<"$dirs")" -eq "$(grep -c . <<<"$pids")" ] || return 1
    # Without a UTF-8 locale lsof writes other letters as \xNN: no path to compare.
    case "$dirs" in *\\x*) return 1 ;; esac
    printf '%s\n' "$dirs"
}

# One cutoff for the whole run: an entry that turns a day old meanwhile waits
# for the next run, and is no failed removal of this one.
cutoff=$(mktemp "${TMPDIR:-/tmp}/trim-lint-caches.XXXXXXXX")
trap 'rm -f -- "$cutoff"' EXIT
perl -e 'my $t = time - 86400; utime($t, $t, $ARGV[0]) or die "utime: $!\n"' "$cutoff"

# old_entries <cache> <find action...>: the action runs on each unused entry.
old_entries() {
    local cache=$1
    shift
    find "$cache" -mindepth 2 -maxdepth 2 -path '*/[0-9a-f][0-9a-f]/*-[ad]' ! -newer "$cutoff" "$@"
}

# size_mb <dir>: 0 for a folder that is gone.
size_mb() { { du -sk "$1" 2>/dev/null || true; } | awk '{kb = $1} END {print int(kb / 1024)}'; }

# checkouts: one path per line; a worktree inside another checkout's folder is
# listed on its own, so a lint there belongs to the deepest match.
checkouts=$(git -C "$ROOT" worktree list --porcelain | sed -n 's/^worktree //p')

# lint_in <checkout>: a lint runs in it, and not in a checkout nested in it.
lint_in() {
    local dir other best
    while IFS= read -r dir; do
        best=""
        while IFS= read -r other; do
            case "$dir/" in
            "$other"/*) [ "${#other}" -le "${#best}" ] || best=$other ;;
            esac
        done <<<"$checkouts"
        [ "$best" != "$1" ] || return 0
    done <<<"$running"
    return 1
}

rc=0
freed=0
while IFS= read -r checkout; do
    cache="$checkout/.build/go-lint"
    [ -d "$cache" ] && [ ! -L "$cache" ] && [ ! -L "$checkout/.build" ] || continue
    # Asked again before each checkout: a lint may have started meanwhile.
    if ! running=$(lint_dirs); then
        echo "skipped $checkout: a lint is running, its folder is unknown"
        continue
    fi
    if lint_in "$checkout"; then
        echo "skipped $checkout: a lint is running"
        continue
    fi
    if [ "$DRY_RUN" -eq 1 ]; then
        echo "$checkout: $({ old_entries "$cache" -print || true; } | wc -l | tr -d ' ') entries to remove of $(size_mb "$cache") MB"
        continue
    fi
    before=$(size_mb "$cache")
    # A lint may still start now. Go refreshes an entry's time when it uses it,
    # and find looks at the time just before it removes a file, so at worst the
    # lint misses an entry and builds it again.
    failed=0
    old_entries "$cache" ! -type d -delete || failed=1
    old_entries "$cache" -type d -exec rm -rf -- {} + || failed=1
    # find on macOS exits 0 even when a removal failed: look at what is left.
    [ -z "$(old_entries "$cache" -print || true)" ] || failed=1
    if [ ! -d "$cache" ]; then
        echo "skipped $checkout: its cache was removed meanwhile"
        continue
    fi
    [ "$failed" -eq 0 ] || rc=1
    after=$(size_mb "$cache")
    freed=$((freed + before - after))
    echo "trimmed $checkout: $before MB -> $after MB"
done <<<"$checkouts"

[ "$DRY_RUN" -eq 1 ] || echo "freed $freed MB"
[ "$rc" -eq 0 ] || echo "trim-lint-caches: some entries could not be removed" >&2
exit "$rc"
