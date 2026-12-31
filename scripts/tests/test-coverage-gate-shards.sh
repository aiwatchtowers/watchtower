#!/bin/bash
# Tests for SHARD=K/N and --merge in scripts/coverage-gate.sh (CI's go-test
# matrix and go-coverage job).
#
# `go` is a stub first in PATH: `go list ./...` prints a fixed module;
# `go test -list` prints TestOne..TestThree; `go test <pkg> -run R
# -coverprofile F` writes a profile covering one block per test R names
# (a.go, b.go, c.go — all three merged: 100 %, one: 33.3 %); any other
# `go test` prints an "ok … coverage: 90.0%" line per package argument.
#
# Covers:
#   - SHARD=1..3/3 deal the module but db: disjoint, union + db = every package
#   - cmd (the heaviest) opens shard 1, alone in this small module
#   - no SHARD and SHARD=1/1 select every package
#   - a malformed SHARD fails (leading zeros included)
#   - shards sharing one COVER_OUT keep each other's profiles
#   - every COVER_WEIGHTS name is a package directory of the tree
#   - each shard checks only its whole packages' thresholds, runs its db
#     slice into COVER_OUT and checks no db threshold; a threshold for a
#     package the tree lacks fails shard 1 only
#   - --merge over the three db profiles checks db's threshold on the merged
#     figure; a missing slice or a second slice set fails it
#   - the unsharded run checks every threshold, db on its merged slices
#   - cmd, db and ai are found in a list longer than a pipe holds (a `| grep -q`
#     there ends its writer by SIGPIPE and loses them)
set -euo pipefail
unset SHARD COVER_TIMINGS COVER_REPORT COVER_OUT COVER_SHARD_EXTRA GITHUB_ACTIONS GITHUB_STEP_SUMMARY COVER_BUDGET COVER_BUDGET_ENFORCE COVER_BUDGET_SPREAD COVER_SHARDS

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
GATE="$SCRIPT_DIR/../coverage-gate.sh"

FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

if ! bash -n "$GATE"; then
    echo "FAIL: coverage-gate.sh does not parse"
    exit 1
fi

TMP="$(mktemp -d "${TMPDIR:-/tmp}/coverage-gate-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin" "$TMP/merge"
: > "$TMP/budget.txt"
export COVER_BUDGET_LIST="$TMP/budget.txt" # not the tracked list

cat > "$TMP/pkgs" <<'EOF'
watchtower
watchtower/cmd
watchtower/internal/ai
watchtower/internal/automations
watchtower/internal/daemon
watchtower/internal/db
watchtower/internal/kb
watchtower/internal/slack
watchtower/internal/sync
watchtower/internal/transporttest
EOF

cat > "$TMP/bin/go" <<EOF
#!/bin/bash
if [[ "\$1" == list ]]; then cat "$TMP/pkgs"; exit 0; fi
shift
if [[ " \$* " == *" -list "* ]]; then printf 'TestOne\nTestTwo\nTestThree\n'; exit 0; fi
prev=""; run=""
for a in "\$@"; do
    if [[ "\$prev" == -run ]]; then run="\$a"; fi
    if [[ "\$prev" == -coverprofile ]]; then
        hit() { if [[ "\$run" == *"\$1"* ]]; then echo 1; else echo 0; fi; }
        printf 'mode: set\n%s/a.go:1.1,2.2 1 %s\n%s/b.go:1.1,2.2 1 %s\n%s/c.go:1.1,2.2 1 %s\n' \
            "\$1" "\$(hit TestOne)" "\$1" "\$(hit TestTwo)" "\$1" "\$(hit TestThree)" > "\$a"
        printf 'ok  \t%s\t0.1s\tcoverage: 1.0%% of statements\n' "\$1"
        exit 0
    fi
    prev="\$a"
done
for a in "\$@"; do
    case "\$a" in watchtower*) printf 'ok  \t%s\t0.1s\tcoverage: 90.0%% of statements\n' "\$a" ;; esac
done
EOF
chmod +x "$TMP/bin/go"
export PATH="$TMP/bin:$PATH"

packages() { SHARD="$1" bash "$GATE" --packages; }
gate() { bash "$GATE" "$@" 2>&1; }

# Partition.
all="$(packages "" | sort)"
[[ "$all" == "$(sort "$TMP/pkgs")" ]] || note_fail "no SHARD: expected every package, got: $all"
[[ "$(packages 1/1 | sort)" == "$all" ]] || note_fail "SHARD=1/1: expected every package"
for k in 1 2 3; do packages "$k/3" > "$TMP/s$k"; done
[[ "$( (cat "$TMP/s1" "$TMP/s2" "$TMP/s3"; echo watchtower/internal/db) | sort)" == "$all" ]] \
    || note_fail "shards 1..3/3 plus db are not a partition of the module"
[[ "$(cat "$TMP/s1")" == watchtower/cmd ]] || note_fail "shard 1/3: expected cmd alone, got: $(cat "$TMP/s1")"
for bad in 0/3 4/3 x/3 3 1/2/3 01/3 1/03; do
    if packages "$bad" > /dev/null 2>&1; then note_fail "SHARD=$bad: expected a failure"; fi
done

# Thresholds per shard; db's profiles handed to --merge.
cat > "$TMP/thresholds" <<'EOF'
watchtower/cmd 40
watchtower/internal/db 90
watchtower/internal/automations 80
EOF
auto_shard=2
if grep -qx watchtower/internal/automations "$TMP/s3"; then auto_shard=3; fi
for k in 1 2 3; do
    out="$(SHARD=$k/3 COVER_OUT="$TMP/out$k" gate "$TMP/thresholds")" || note_fail "shard $k: expected a pass, got: $out"
    [[ "$out" != *"✓ watchtower/internal/db"* && "$out" == *"watchtower/internal/db[shard $k/3]"* ]] \
        || note_fail "shard $k: expected its db slice run and db unchecked, got: $out"
    [[ "$(ls "$TMP/out$k")" == "watchtower_internal_db.${k}of3.cov" ]] \
        || note_fail "shard $k: expected its db profile, got: $(ls "$TMP/out$k")"
    cp "$TMP/out$k"/*.cov "$TMP/merge/"
    if [[ $k -eq 1 ]]; then
        want='✓ watchtower/cmd 100.0% (≥ 40%)'; n=1
    elif [[ $k -eq $auto_shard ]]; then
        want='✓ watchtower/internal/automations 90.0%'; n=1
    else
        want='PASSED'; n=0
    fi
    [[ "$out" == *"$want"* && "$out" == *"PASSED ($n package(s) checked)"* ]] \
        || note_fail "shard $k: expected '$want' and $n checked, got: $out"
done

# Shards sharing one COVER_OUT (a local run in one checkout) keep each
# other's profiles and any other file there.
mkdir -p "$TMP/shared"
touch "$TMP/shared/keep.txt"
for k in 1 2 3; do SHARD=$k/3 COVER_OUT="$TMP/shared" gate "$TMP/thresholds" > /dev/null || note_fail "shared COVER_OUT: shard $k failed"; done
[[ "$(ls "$TMP/shared" | tr '\n' ' ')" == "keep.txt watchtower_internal_db.1of3.cov watchtower_internal_db.2of3.cov watchtower_internal_db.3of3.cov " ]] \
    || note_fail "shared COVER_OUT: expected every shard's profile and keep.txt, got: $(ls "$TMP/shared")"

out="$(gate --merge "$TMP/merge" "$TMP/thresholds")" || note_fail "merge: expected a pass, got: $out"
[[ "$out" == *"✓ watchtower/internal/db 100.0% (≥ 90%)"* && "$out" == *"PASSED (1 package(s) checked)"* ]] \
    || note_fail "merge: expected db alone checked on the merged figure, got: $out"
if out="$(COVER_SHARDS=4 gate --merge "$TMP/merge" "$TMP/thresholds")"; then note_fail "merge: 3 profiles must fail when 4 are expected"; fi
[[ "$out" == *"are of 3 shard(s), expected '4'"* ]] || note_fail "merge: expected the count line, got: $out"
rm "$TMP/merge/watchtower_internal_db.2of3.cov"
if out="$(gate --merge "$TMP/merge" "$TMP/thresholds")"; then note_fail "merge: a missing slice must fail"; fi
[[ "$out" == *"slice 2of3 missing"* ]] || note_fail "merge: expected the missing-slice line, got: $out"
cp "$TMP/out2"/*.cov "$TMP/merge/"
cp "$TMP/out1/watchtower_internal_db.1of3.cov" "$TMP/merge/watchtower_internal_db.1of2.cov"
if out="$(gate --merge "$TMP/merge" "$TMP/thresholds")"; then note_fail "merge: two slice sets must fail"; fi
rm "$TMP/merge/watchtower_internal_db.1of2.cov"

out="$(gate "$TMP/thresholds")" || note_fail "unsharded: expected a pass, got: $out"
[[ "$out" == *"✓ watchtower/cmd 100.0% (≥ 40%)"* && "$out" == *"✓ watchtower/internal/db 100.0%"* \
    && "$out" == *"PASSED (3 package(s) checked)"* ]] \
    || note_fail "unsharded: expected cmd, db and automations checked, got: $out"

# A threshold for a package the tree lacks.
echo "watchtower/internal/gone 10" >> "$TMP/thresholds"
if out="$(SHARD=1/3 COVER_OUT="$TMP/out1" gate "$TMP/thresholds")"; then
    note_fail "shard 1: a threshold for a missing package must fail"
fi
[[ "$out" == *"internal/gone listed in thresholds but missing"* ]] || note_fail "shard 1: expected the missing-package line, got: $out"
for k in 2 3; do
    out="$(SHARD=$k/3 COVER_OUT="$TMP/out$k" gate "$TMP/thresholds")" || note_fail "shard $k: a missing package fails shard 1 only, got: $out"
done
out="$(gate --merge "$TMP/merge" "$TMP/thresholds")" || note_fail "merge: a missing package fails shard 1 only, got: $out"
if out="$(gate "$TMP/thresholds")"; then
    note_fail "unsharded: a threshold for a missing package must fail"
fi
[[ "$out" == *"internal/gone listed in thresholds but missing"* ]] || note_fail "unsharded: expected the missing-package line, got: $out"

# Every COVER_WEIGHTS name is a package of the tree: a stale name would fall
# back to the default weight and quietly skew the split.
REPO="$(cd "$SCRIPT_DIR/../.." && pwd)"
weights="$(sed -n 's/^COVER_WEIGHTS="\(.*\)"$/\1/p' "$GATE")"
[[ -n "$weights" ]] || note_fail "COVER_WEIGHTS not found in coverage-gate.sh"
# shellcheck disable=SC2086 # one word per name and weight
set -- $weights
while [[ $# -ge 2 ]]; do
    if ! ls "$REPO/internal/$1"/*.go > /dev/null 2>&1; then
        note_fail "COVER_WEIGHTS names internal/$1, which has no Go files"
    fi
    shift 2
done

# A list of ~330 KB, cmd and db near its start: several times a pipe's 64 KB, so
# the writer is still writing when the reader has taken a buffer and left.
pad="$(printf '%0300d' 0)"
cp "$TMP/pkgs" "$TMP/pkgs.small"
for i in $(seq 1 1000); do echo "watchtower/internal/z$pad$i"; done >> "$TMP/pkgs"
printf 'watchtower/cmd 40\nwatchtower/internal/db 40\n' > "$TMP/thresholds.long"
# ai's figure is near the start of the results, where its lookup stops reading.
{ cat "$TMP/thresholds.long"; echo 'watchtower/internal/ai 40'; } > "$TMP/thresholds.long3"
out="$(gate "$TMP/thresholds.long3" 2>&1)" || note_fail "long list: expected a pass, got: $(tail -3 <<<"$out")"
[[ "$out" == *"watchtower/cmd[shard 1/"* ]] || note_fail "long list: cmd must run as slices"
[[ "$out" == *"PASSED (3 package(s) checked)"* ]] || note_fail "long list: cmd, db and ai thresholds must be checked"
out="$(SHARD=2/3 COVER_OUT="$TMP/long" gate "$TMP/thresholds.long" 2>&1)" || note_fail "long list, shard 2: got: $(tail -3 <<<"$out")"
[[ -f "$TMP/long/watchtower_internal_db.2of3.cov" ]] || note_fail "long list: shard 2 must run its db slice"
# db is in the tree, but its threshold is the merge's: shard 1 checks cmd only.
out="$(SHARD=1/3 COVER_OUT="$TMP/long1" gate "$TMP/thresholds.long" 2>&1)" || note_fail "long list, shard 1: got: $(tail -3 <<<"$out")"
[[ "$out" == *"PASSED (1 package(s) checked)"* ]] || note_fail "long list: shard 1 must check cmd's threshold only"
mv "$TMP/pkgs.small" "$TMP/pkgs"

if [[ $FAILURES -ne 0 ]]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "PASS: coverage-gate shards"
