#!/bin/bash
# Every Go entry point the repo owns builds with -trimpath (#2403): the Makefile's
# GOFLAGS, the two build scripts, the workflows and the tracked Claude Code env.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

# make 3.81 (macOS) has no --eval: feed the probe rule through a second makefile on stdin.
mk() { printf 'p:;@echo $$GOFLAGS\n' | env -u MAKEFLAGS -u MFLAGS make --no-print-directory -f Makefile -f - "$@" p 2>&1 | tail -1; }

for s in build-app.sh build-linux.sh; do
    grep -Eq 'go build( [^\\]*)? -trimpath' "$ROOT/scripts/$s" || note_fail "scripts/$s: go build lacks -trimpath"
done

got="$(cd "$ROOT" && unset GOFLAGS && mk)"
[ "$got" = "-trimpath" ] || note_fail "Makefile GOFLAGS is '$got', want '-trimpath'"
got="$(cd "$ROOT" && GOFLAGS=-mod=mod mk)"
[ "$got" = "-mod=mod -trimpath" ] || note_fail "Makefile with GOFLAGS=-mod=mod gives '$got', want '-mod=mod -trimpath'"
got="$(cd "$ROOT" && GOFLAGS='-mod=mod -trimpath' mk)"
[ "$got" = "-mod=mod -trimpath" ] || note_fail "Makefile with -trimpath preset gives '$got' (duplicated?)"

got="$(cd "$ROOT" && unset GOFLAGS && mk GOFLAGS=-mod=readonly)"
[ "$got" = "-mod=readonly -trimpath" ] || note_fail "Makefile with command-line GOFLAGS gives '$got', want '-mod=readonly -trimpath'"
got="$(cd "$ROOT" && GOFLAGS=-mod=mod mk GOFLAGS=-mod=readonly)"
[ "$got" = "-mod=readonly -trimpath" ] || note_fail "Makefile with env and command-line GOFLAGS gives '$got'"
got="$(cd "$ROOT" && unset GOFLAGS && mk 'GOFLAGS=-mod=readonly -trimpath')"
[ "$got" = "-mod=readonly -trimpath" ] || note_fail "Makefile with command-line -trimpath gives '$got' (duplicated?)"

for t in lint lint-diff; do
    # A known GOFLAGS: -mod=readonly must survive, -trimpath must go.
    got="$(cd "$ROOT" && env -u MAKEFLAGS -u MFLAGS GOFLAGS='-mod=readonly -trimpath' make -n "$t" 2>&1 | grep 'bash scripts/lint-go.sh' || true)"
    case "$got" in *"bash scripts/lint-go.sh"*) ;; *) note_fail "make -n $t bypasses the lint cache wrapper"; continue ;; esac
    case "$got" in *"GOFLAGS='-mod=readonly'"*) ;; *) note_fail "make $t: golangci-lint GOFLAGS is not '-mod=readonly' (trimpath stripped, rest kept): $got" ;; esac
done

# The lint job does not go through lint-go.sh: its GC settings match by hand.
lint_job=$(awk '/^  go-lint:/{f=1;next} f&&/^  [a-z]/{f=0} f' "$ROOT/.github/workflows/ci.yml")
grep -Eq '^      GOFLAGS: -trimpath=false$' <<<"$lint_job" || note_fail "ci.yml go-lint job does not disable trimpath"
for kv in GOGC=400 GOMEMLIMIT=6GiB; do
    grep -Eq "^      ${kv%%=*}: ${kv#*=}\$" <<<"$lint_job" || note_fail "ci.yml go-lint job does not set $kv"
done

# Each checkout keeps its own lint cache between runs, and none of them touches
# the shared one. The script runs from a copy in each fixture checkout.
fixture=$(mktemp -d "${TMPDIR:-/tmp}/watchtower-lint-test.XXXXXXXX")
fixture=$(cd "$fixture" && pwd -P)
trap 'rm -rf -- "$fixture"' EXIT
mkdir "$fixture/bin" "$fixture/shared"
touch "$fixture/shared/keep"
for checkout in checkout-a checkout-b; do
    mkdir -p "$fixture/$checkout/scripts"
    cp "$ROOT/scripts/lint-go.sh" "$ROOT/scripts/local-limits.sh" "$fixture/$checkout/scripts/"
done
cat > "$fixture/bin/golangci-lint" <<'STUB'
#!/bin/bash
set -euo pipefail
printf '%s\n' "$GOCACHE" > "$PWD/cache"
printf '%s\n' "$@" > "$PWD/args"
printf '%s %s\n' "${GOGC:-}" "${GOMEMLIMIT:-}" > "$PWD/gc"
test "$GOFLAGS" = "-mod=readonly -trimpath=false"
echo run >> "$GOCACHE/archive"
if [ "${LINT_TEST_SIGNAL:-}" = TERM ]; then kill -TERM $$; fi
exit "$LINT_TEST_EXIT"
STUB
chmod +x "$fixture/bin/golangci-lint"
run_lint() (
    cd "$fixture/$1"
    unset GOGC GOMEMLIMIT
    if [ -n "${LINT_TEST_GOGC:-}" ]; then export GOGC="$LINT_TEST_GOGC"; fi
    PATH="$fixture/bin:$PATH" GOCACHE="$fixture/shared" \
        GOFLAGS=-mod=readonly LINT_TEST_EXIT="$2" \
        LINT_TEST_SIGNAL="${LINT_TEST_SIGNAL:-}" bash scripts/lint-go.sh --new-from-rev origin/main ./...
)

LINT_TEST_GOGC=50 run_lint checkout-a 0 || note_fail "lint with a caller's GOGC failed"
[ "$(cat "$fixture/checkout-a/gc")" = "50 6GiB" ] || note_fail "lint dropped the caller's GOGC"
run_lint checkout-a 0 || note_fail "lint success did not return zero"
[ "$(cat "$fixture/checkout-a/gc")" = "400 6GiB" ] || note_fail "lint does not set its GC limits"
status=0
run_lint checkout-b 7 || status=$?
[ "$status" -eq 7 ] || note_fail "lint failure lost exit status $status"
for checkout in checkout-a checkout-b; do
    [ "$(cat "$fixture/$checkout/cache")" = "$fixture/$checkout/.build/go-lint" ] ||
        note_fail "lint in $checkout used the cache $(cat "$fixture/$checkout/cache")"
    expected_args=$(printf '%s\n' run --new-from-rev origin/main ./...)
    [ "$(cat "$fixture/$checkout/args")" = "$expected_args" ] || note_fail "lint changed the linter arguments"
done
status=0
LINT_TEST_SIGNAL=TERM run_lint checkout-b 0 || status=$?
[ "$status" -eq 143 ] || note_fail "lint interruption returned $status"
# Two runs each: the second, after a failure too, found the first one's cache.
for checkout in checkout-a checkout-b; do
    [ "$(grep -c run "$fixture/$checkout/.build/go-lint/archive")" -eq 2 ] || note_fail "$checkout did not keep its lint cache"
done
[ -f "$fixture/shared/keep" ] && [ ! -e "$fixture/shared/archive" ] || note_fail "lint touched the shared cache"
git -C "$ROOT" check-ignore -q .build/go-lint/x || note_fail ".build/go-lint is not ignored by git"

for w in "$ROOT"/.github/workflows/*.yml; do
    grep -Eq '^  GOFLAGS: -trimpath$' "$w" || note_fail "$(basename "$w"): no top-level GOFLAGS: -trimpath"
done

grep -q '"GOFLAGS": "-trimpath"' "$ROOT/.claude/settings.json" || note_fail ".claude/settings.json lacks GOFLAGS -trimpath"

if [ "$FAILURES" -ne 0 ]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "OK"
