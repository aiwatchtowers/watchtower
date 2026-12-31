#!/bin/bash
# Tests the measured shard weights of scripts/coverage-gate.sh: COVER_TIMINGS
# (weights in), COVER_REPORT (a shard's report out), --shards (the check that
# every package ran in one shard, and the next timings), and ci.yml's wiring.
#
# testdata/go-test-seconds.txt holds a real run's figures. `go` is a stub first
# in PATH: `go list ./...` prints $TMP/pkgs, `go test` prints canned results.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
GATE="$SCRIPT_DIR/../coverage-gate.sh"
CI="$SCRIPT_DIR/../../.github/workflows/ci.yml"
FIXTURE="$SCRIPT_DIR/testdata/go-test-seconds.txt"
DB=watchtower/internal/db
unset SHARD COVER_TIMINGS COVER_REPORT COVER_OUT

FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

TMP="$(mktemp -d "${TMPDIR:-/tmp}/coverage-timings-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin"
fresh_dir() { mktemp -d "$TMP/d.XXXXXX"; }

cat > "$TMP/bin/go" <<EOF
#!/bin/bash
if [[ "\$1" == list ]]; then cat "$TMP/pkgs"; exit 0; fi
if [[ -e "$TMP/red" ]]; then echo FAIL; exit 1; fi
shift
if [[ -n "\${COVER_TIMINGS:-}\${COVER_REPORT:-}" ]]; then echo "the tests see COVER_TIMINGS or COVER_REPORT"; exit 1; fi
if [[ " \$* " == *" -list "* ]]; then printf 'TestOne\nTestTwo\nTestThree\n'; exit 0; fi
prev=""
for a in "\$@"; do
    if [[ "\$prev" == -coverprofile ]]; then
        printf 'mode: set\n%s/a.go:1.1,2.2 1 1\n' "\$1" > "\$a"
        printf 'ok  \t%s\t10.5s\tcoverage: 1.0%% of statements\n' "\$1"
        exit 0
    fi
    prev="\$a"
done
for a in "\$@"; do
    case "\$a" in
        */cached) printf 'ok  \t%s\t(cached)\tcoverage: 90.0%% of statements\n' "\$a" ;;
        */notests) printf '\t%s\t\tcoverage: 0.0%% of statements\n' "\$a" ;;
        watchtower*) printf 'ok  \t%s\t7.25s\tcoverage: 90.0%% of statements\n' "\$a" ;;
    esac
done
EOF
chmod +x "$TMP/bin/go"
export PATH="$TMP/bin:$PATH"

# deal <n> <timings> <dir>: each shard's packages into <dir>/s<k>.
deal() {
    local k
    mkdir -p "$3"
    for ((k = 1; k <= $1; k++)); do COVER_TIMINGS="$2" SHARD="$k/$1" bash "$GATE" --packages > "$3/s$k"; done
}
# once <label> <n> <timings>: every package but db lands in exactly one shard.
once() {
    local d
    d="$(fresh_dir)"
    deal "$2" "$3" "$d"
    [[ "$(cat "$d"/s* | sort)" == "$(grep -vxF "$DB" "$TMP/pkgs" | sort)" ]] \
        || note_fail "$1: the $2 shards are not a partition of the packages"
}
# report <dir> <k> <wall> <db seconds>: the report of shard k of 3, which ran
# the packages in $TMP/before/s<k> in the fixture's seconds.
report() {
    awk -v wall="$3" -v db="$4" '
        FILENAME ~ /pkgs$/ { print "tree", $1; next }
        FILENAME ~ /seconds$/ { if ($1 != "db" && $2 != "-") s[$1] = $2; next }
        { print "ran", $1; if ($1 in s) print "time", $1, s[$1] }
        END { print "wall", wall; print "time watchtower/internal/db", db }' \
        "$TMP/pkgs" "$TMP/seconds" "$TMP/before/s$2" > "$1/shard.${2}of3.txt"
}

grep -v '^#' "$FIXTURE" > "$TMP/seconds"
awk '$1 != "db" { print $1 }' "$TMP/seconds" > "$TMP/pkgs"

# The real run: static weights, its reports, the timings, the next split.
deal 3 "" "$TMP/before"
mkdir -p "$TMP/reports"
while read -r _ k secs wall; do report "$TMP/reports" "$k" "$wall" "$secs"; done < <(grep '^db ' "$TMP/seconds")
timings="$(bash "$GATE" --shards "$TMP/reports" 2> "$TMP/err")" || note_fail "--shards over a full set failed: $(cat "$TMP/err")"
deal 3 "$timings" "$TMP/after"
once "measured timings" 3 "$timings"
once "measured timings" 4 "$timings"
# sums <dir>: each shard's seconds, cmd's scaled as in the timings.
sums() {
    local k
    for k in 1 2 3; do awk 'NR == FNR { w[$1] = $2; next } { t += w[$1] } END { printf "%d ", t }' <(echo "$timings") "$1/s$k"; done
}
# spread_pct <sums>: how far the heaviest shard is above the lightest.
spread_pct() { awk '{ lo = hi = $1; for (i = 2; i <= NF; i++) { if ($i < lo) lo = $i; if ($i > hi) hi = $i }; printf "%d", 100 * (hi - lo) / lo }' <<<"$1"; }
before="$(sums "$TMP/before")"
after="$(sums "$TMP/after")"
echo "shard seconds, static weights: $before(spread $(spread_pct "$before") %)"
echo "shard seconds, measured:       $after(spread $(spread_pct "$after") %)"
[[ "$(spread_pct "$after")" -le 10 ]] || note_fail "the measured split is uneven: $after"

# The crowded cmd shard's seconds are scaled down; shard 2's stay as measured.
cmd="$(awk '$1 == "watchtower/cmd" { print $2 }' <<<"$timings")"
[[ "$cmd" -gt 1200 && "$cmd" -lt 1500 ]] || note_fail "cmd weighs $cmd, want its 2024 s scaled to about 1300"
grep -qx "watchtower/internal/workbenchfolders 263" <<<"$timings" || note_fail "an uncrowded shard's seconds must stay as measured"
if grep -q "^$DB " <<<"$timings"; then note_fail "db is not dealt and must have no weight"; fi

# Fallbacks: whatever the timings are, every package runs once.
static="$(cat "$TMP/before"/s*)"
same_as_static() {
    local d
    d="$(fresh_dir)"
    deal 3 "$2" "$d"
    [[ "$(cat "$d"/s*)" == "$static" ]] || note_fail "$1: expected the static split"
}
same_as_static "no entry" ""
same_as_static "blank" $' \n '
same_as_static "garbled" $'\x01\x02 <html> watchtower/cmd -5 watchtower/internal/ai 1e9 watchtower/internal/kb 12345678901 {"a":1} watchtower/internal/db'
same_as_static "a removed package" "watchtower/internal/gone 5000"
once "a file cut at its end" 3 "${timings:0:700}"
once "a file cut at its start" 3 "${timings:701}"
deal 3 "$(tr '\n' ' ' <<<"$timings")" "$TMP/flat"
[[ "$(cat "$TMP/flat"/s*)" == "$(cat "$TMP/after"/s*)" ]] || note_fail "the gate job's one-line form must give the same split"

# A package without an entry takes its static weight (cmd: 1040), else the
# default 3, which is above x's measured 2.
cp "$TMP/pkgs" "$TMP/pkgs.full"
printf '%s\n' watchtower/cmd "$DB" watchtower/internal/x watchtower/internal/zznew > "$TMP/pkgs"
deal 2 "watchtower/internal/x 2" "$TMP/part"
[[ "$(tr '\n' ' ' < "$TMP/part/s1")" == "watchtower/cmd " ]] || note_fail "cmd without an entry must keep CMD_WEIGHT"
[[ "$(tr '\n' ' ' < "$TMP/part/s2")" == "watchtower/internal/zznew watchtower/internal/x " ]] \
    || note_fail "a new package must weigh the default"
cp "$TMP/pkgs.full" "$TMP/pkgs"

# --shards refuses anything but one shard per package.
refuses() {
    local out
    if out="$(bash "$GATE" --shards "$BAD" 2>&1)"; then note_fail "$1: --shards must fail"; fi
    [[ "$out" == *"$2"* ]] || note_fail "$1: expected '$2', got: $(tail -3 <<<"$out")"
}
bad_copy() { BAD="$(fresh_dir)"; cp "$TMP/reports"/* "$BAD/"; }
# The hazard itself: shard 2 dealt by other weights than shards 1 and 3.
bad_copy
{ grep '^tree ' "$TMP/reports/shard.2of3.txt"; sed 's/^/ran /' "$TMP/after/s2"; } > "$BAD/shard.2of3.txt"
refuses "shards with different timings" "ran in 2 of 3 shards, want 1"
refuses "shards with different timings" "ran in 0 of 3 shards, want 1"
bad_copy; rm "$BAD/shard.3of3.txt"
refuses "a missing report" "shard report 3of3 missing"
bad_copy; for k in 1 2; do cp "$BAD/shard.${k}of3.txt" "$BAD/shard.${k}of2.txt"; done
refuses "two sets of reports" "not one set"
BAD="$(fresh_dir)"
refuses "no reports" "no shard report files"
for k in 1 2 3; do : > "$BAD/shard.${k}of3.txt"; done
refuses "empty reports" "list no packages"
bad_copy; echo "tree watchtower/internal/extra" >> "$BAD/shard.1of3.txt"
refuses "different trees" "is in the package list of 1 of 3 shards"

# A new figure is averaged with the old one.
again="$(COVER_TIMINGS="watchtower/internal/workbenchfolders 163" bash "$GATE" --shards "$TMP/reports" 2> /dev/null)" || true
grep -qx "watchtower/internal/workbenchfolders 213" <<<"$again" || note_fail "a new figure must be averaged with the old one"

# End to end: real shard runs (stubbed go) with one COVER_TIMINGS.
printf '%s\n' watchtower/cmd watchtower/internal/a watchtower/internal/cached "$DB" watchtower/internal/notests > "$TMP/pkgs"
: > "$TMP/thresholds"
old="watchtower/internal/a 11 watchtower/internal/cached 40 watchtower/internal/gone 9"
for k in 1 2 3; do
    out="$(COVER_TIMINGS="$old" COVER_REPORT=1 SHARD=$k/3 COVER_OUT="$TMP/out" bash "$GATE" "$TMP/thresholds" 2>&1)" \
        || note_fail "shard $k failed: $out"
    [[ "$out" == *"2 of 4 weights measured"* ]] || note_fail "shard $k: expected its weights line, got: $out"
done
grep -qhx "time watchtower/cmd 63" "$TMP/out"/shard.*.txt || note_fail "cmd's report must add up its six slices"
next="$(COVER_TIMINGS="$old" bash "$GATE" --shards "$TMP/out" 2> "$TMP/err")" || note_fail "end to end: --shards failed: $(cat "$TMP/err")"
# The stub's wall-clock is about nothing, so the measured figures are not pinned.
[[ "$(cut -d' ' -f1 <<<"$next" | tr '\n' ' ')" == "watchtower/cmd watchtower/internal/a watchtower/internal/cached " ]] \
    || note_fail "next timings: expected cmd, a and cached (no db, notests, gone), got: $next"
grep -qx "watchtower/internal/cached 40" <<<"$next" || note_fail "a cached result must keep the old figure, got: $next"

# Without COVER_REPORT a shard writes no report; a red shard leaves none.
COVER_OUT="$TMP/plain" SHARD=1/3 bash "$GATE" "$TMP/thresholds" > /dev/null 2>&1 || note_fail "a plain shard failed"
[[ "$(ls "$TMP/plain")" == "watchtower_internal_db.1of3.cov" ]] || note_fail "a plain shard must write its db profile only"
touch "$TMP/red"
if COVER_REPORT=1 COVER_OUT="$TMP/out" SHARD=1/3 bash "$GATE" "$TMP/thresholds" > /dev/null 2>&1; then note_fail "a red shard must fail"; fi
[[ ! -e "$TMP/out/shard.1of3.txt" ]] || note_fail "a red shard must leave no report"

# ci.yml: the timings are read once, in the gate job, and only main saves them.
job() { awk -v j="  $1:" '$0 == j { on = 1; print; next } on && /^  [a-z][a-z0-9-]*:$/ { exit } on' "$CI"; }
has() { grep -qF -- "$2" <<<"$(job "$1")" || note_fail "ci.yml's $1 job lacks: $2"; }
# shellcheck disable=SC2016 # GitHub expressions, verbatim
{
    has gate 'gotimings: ${{ steps.gotimings.outputs.timings }}'
    has gate 'restore-keys: go-test-timings-'
    has go-test 'COVER_TIMINGS: ${{ needs.gate.outputs.gotimings }}'
    has go-test 'COVER_REPORT: "1"'
    has go-coverage 'COVER_TIMINGS: ${{ needs.gate.outputs.gotimings }}'
    has go-coverage './scripts/coverage-gate.sh --shards coverage-in > go-test-timings.txt'
    has go-coverage 'key: go-test-timings-${{ github.run_id }}-${{ github.run_attempt }}'
}
if grep -q 'actions/cache' <<<"$(job go-test)"; then note_fail "a Go Test shard must not read a cache of its own"; fi
grep -A1 'name: Save Go Test timings' "$CI" | grep -F "if: github.event_name == 'push' && github.ref == 'refs/heads/main'" > /dev/null \
    || note_fail "only a push to main may save the timings"

# The gate's own step: a normal file on one line; none or an oversized one, empty.
step="$(job gate | awk '/^      - id: gotimings$/ { on = 1; next } on && /^ *$/ { exit } on && r { sub(/^          /, ""); print } on && /run: \|/ { r = 1 }')"
[[ -n "$step" ]] || note_fail "the gate's gotimings step was not found"
mkdir -p "$TMP/step"
gate_step() { (cd "$TMP/step" && : > out && GITHUB_OUTPUT=out bash -e -c "$step" && cat out); }
[[ -z "$(gate_step)" ]] || note_fail "gate step: no file must give no output"
printf 'watchtower/cmd 5\nwatchtower/x 6\n' > "$TMP/step/go-test-timings.txt"
[[ "$(gate_step)" == "timings=watchtower/cmd 5 watchtower/x 6 " ]] || note_fail "gate step: got '$(gate_step)'"
printf '%070000d\n' 0 > "$TMP/step/go-test-timings.txt"
[[ -z "$(gate_step)" ]] || note_fail "gate step: an oversized file must give no output"

if [[ $FAILURES -ne 0 ]]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "PASS: coverage-gate timings"
