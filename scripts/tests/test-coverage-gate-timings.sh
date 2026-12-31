#!/bin/bash
# Tests the measured shard weights of scripts/coverage-gate.sh: COVER_TIMINGS
# (weights in), COVER_REPORT (a shard's report out), --shards (the check that
# every package was dealt to one shard, and the next timings), and ci.yml's wiring.
#
# testdata/go-test-seconds.txt holds a real run's figures. `go` is a stub first
# in PATH: `go list ./...` prints $TMP/pkgs, `go test` prints canned results.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
GATE="$SCRIPT_DIR/../coverage-gate.sh"
CI="$SCRIPT_DIR/../../.github/workflows/ci.yml"
FIXTURE="$SCRIPT_DIR/testdata/go-test-seconds.txt"
DB=watchtower/internal/db
unset SHARD COVER_TIMINGS COVER_REPORT COVER_OUT COVER_SHARD_EXTRA GITHUB_ACTIONS GITHUB_STEP_SUMMARY COVER_BUDGET COVER_BUDGET_ENFORCE COVER_BUDGET_SPREAD COVER_SHARDS

FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

TMP="$(mktemp -d "${TMPDIR:-/tmp}/coverage-timings-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin"
: > "$TMP/budget.txt"
export COVER_BUDGET_LIST="$TMP/budget.txt" # not the tracked list
fresh_dir() { mktemp -d "$TMP/d.XXXXXX"; }

cat > "$TMP/bin/go" <<EOF
#!/bin/bash
if [[ -e "$TMP/nolist" ]]; then echo "go list broke" >&2; exit 1; fi
if [[ "\$1" == list ]]; then cat "$TMP/pkgs"; exit 0; fi
if [[ -e "$TMP/red" ]]; then echo FAIL; exit 1; fi
shift
if [[ -n "\${COVER_TIMINGS:-}\${COVER_REPORT:-}\${COVER_SHARD_EXTRA:-}" ]]; then echo "the tests see a COVER_ variable"; exit 1; fi
if [[ " \$* " == *" -list "* ]]; then printf 'TestOne\nTestTwo\nTestThree\n'; exit 0; fi
prev=""
for a in "\$@"; do
    if [[ "\$prev" == -coverprofile ]]; then
        printf 'mode: set\n%s/a.go:1.1,2.2 1 1\n' "\$1" > "\$a"
        took=10.5s
        if [[ -e "$TMP/cachedslice" && "\$a" == */0.cov ]]; then took="(cached)"; fi
        printf 'ok  \t%s\t%s\tcoverage: 1.0%% of statements\n' "\$1" "\$took"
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
# report <dir> <k> <wall> <db seconds> [<n> <dealt>]: the report of shard k of
# n (3), which ran the packages in <dealt>/s<k> ($TMP/before) in the fixture's
# seconds.
report() {
    awk -v wall="$3" -v db="$4" '
        FILENAME ~ /pkgs$/ { print "tree", $1; next }
        FILENAME ~ /seconds$/ { if ($1 != "db" && $2 != "-") s[$1] = $2; next }
        { print "ran", $1; if ($1 in s) print "time", $1, s[$1] }
        END { print "wall", wall; print "time watchtower/internal/db", db }' \
        "$TMP/pkgs" "$TMP/seconds" "${6:-$TMP/before}/s$2" > "$1/shard.${2}of${5:-3}.txt"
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
# loads <dir> <n> <extra2> <extra3> [<timings>]: each shard's weight in those
# timings, its db slice's included, plus the extra wall-clock seconds of shards
# 2 and 3 at LANES (3.5) package seconds each.
loads() {
    local k
    for ((k = 1; k <= $2; k++)); do
        awk -v e="$(( k == 2 ? $3 : k == 3 ? $4 : 0 ))" -v db="$DB#${k}of$2" 'NR == FNR { w[$1] = $2; next } { t += ($1 in w) ? w[$1] : 3 } END { printf "%d ", t + w[db] + 3.5 * e }' \
            <(echo "${5:-$timings}") "$1/s$k"
    done
}
# level <loads>: the heaviest is within 10 % of the lightest.
level() { awk '{ lo = hi = $1; for (i = 2; i <= NF; i++) { if ($i < lo) lo = $i; if ($i > hi) hi = $i }; exit !(hi <= 1.1 * lo) }' <<<"$1"; }
# Scored with the weights it was dealt by, this only shows that the timings
# (and the extra) are used; it says nothing about the balance of a real run.
even="$(loads "$TMP/after" 3 0 0)"
level "$even" || note_fail "the split does not follow the timings: $even"

# COVER_SHARD_EXTRA: shards 2 and 3 get that much less, still a partition.
export COVER_SHARD_EXTRA="2 100 3 55"
once "extra load" 3 "$timings"
once "extra load, static weights" 3 ""
once "extra load, 4 shards" 4 "$timings"
deal 3 "$timings" "$TMP/extra"
unset COVER_SHARD_EXTRA
echo "weights dealt, no extra: $even; with it: $(loads "$TMP/extra" 3 0 0)"
level "$(loads "$TMP/extra" 3 100 55)" || note_fail "the split does not follow COVER_SHARD_EXTRA: $(loads "$TMP/extra" 3 100 55)"

# An extra for a shard there is not, or half a pair, fails the deal.
for bad in "5 100" "0 100" "2 100 3" "2 abc" "2 -1" "2 1.2.3"; do
    if out="$(COVER_SHARD_EXTRA="$bad" SHARD=1/4 bash "$GATE" --packages 2>&1)"; then note_fail "COVER_SHARD_EXTRA='$bad' of 4 shards must fail"; fi
    [[ "$out" == *"COVER_SHARD_EXTRA must be"* ]] || note_fail "COVER_SHARD_EXTRA='$bad': got: $(tail -3 <<<"$out")"
done

# One shard checks the pairs as any other count does; seconds may be decimal;
# a run without SHARD never reads them.
if out="$(COVER_SHARD_EXTRA="2 100" SHARD=1/1 bash "$GATE" --packages 2>&1)"; then note_fail "COVER_SHARD_EXTRA='2 100' of 1 shard must fail"; fi
[[ "$out" == *"COVER_SHARD_EXTRA must be"* ]] || note_fail "COVER_SHARD_EXTRA of 1 shard: got: $(tail -3 <<<"$out")"
for good in "1 1/1" "2 1/4"; do
    COVER_SHARD_EXTRA="${good% *} 0.5" SHARD="${good#* }" bash "$GATE" --packages > /dev/null 2>&1 \
        || note_fail "COVER_SHARD_EXTRA='${good% *} 0.5' of SHARD=${good#* } must pass"
done
COVER_SHARD_EXTRA="9 abc" bash "$GATE" --packages > /dev/null 2>&1 || note_fail "without SHARD, COVER_SHARD_EXTRA must be ignored"

# db's slices: a figure each, keyed by the shard count, from the shards' reports.
# Shard 1's is scaled down with the rest of cmd's shard (441.2 s measured).
for want in "1of3 287" "2of3 624" "3of3 457"; do
    grep -qx "$DB#$want" <<<"$timings" || note_fail "expected db slice $want: $timings"
done

# Four shards: a figure per slice of 4, an old #4of4 one averaged with the new,
# the 3-shard keys dropped, and a deal loaded by the new ones.
deal 4 "$timings" "$TMP/before4"
mkdir -p "$TMP/reports4"
for r in "1 600 400" "2 100000 200" "3 100000 300" "4 100000 900"; do
    read -r k wall secs <<<"$r"
    report "$TMP/reports4" "$k" "$wall" "$secs" 4 "$TMP/before4"
done
four="$(COVER_TIMINGS="$timings $DB#4of4 100" bash "$GATE" --shards "$TMP/reports4" 2> "$TMP/err")" || note_fail "--shards over 4 reports failed: $(cat "$TMP/err")"
got="$(grep "^$DB#" <<<"$four" | sed "s|^$DB#||" | tr '\n' ',')"
[[ "$got" == "1of4 346,2of4 200,3of4 300,4of4 500," ]] || note_fail "4 reports: expected db's four slices, got: $got"
once "4-shard keys" 4 "$four"
deal 4 "$four" "$TMP/after4"
deal 4 "$(grep -v "^$DB#" <<<"$four")" "$TMP/unloaded4"
[[ "$(cat "$TMP/after4/s4")" != "$(cat "$TMP/unloaded4/s4")" ]] || note_fail "4-shard keys must load the deal"
level "$(loads "$TMP/after4" 4 0 0 "$four")" || note_fail "4 shards do not follow db's slices: $(loads "$TMP/after4" 4 0 0 "$four")"
# A slice figure loads its shard: with db 2 heavy, shard 2 gets less.
heavy="$(sed "s|^$DB#2of3 .*|$DB#2of3 1500|" <<<"$timings")"
deal 3 "$heavy" "$TMP/heavy"
once "a heavy db slice" 3 "$heavy"
level "$(loads "$TMP/heavy" 3 0 0 "$heavy")" || note_fail "the split does not follow db's slices: $(loads "$TMP/heavy" 3 0 0 "$heavy")"
[[ "$(cat "$TMP/heavy/s2")" != "$(cat "$TMP/after/s2")" ]] || note_fail "a heavier db slice must change its shard's packages"
# Without a figure for every slice of this count, slices count for nothing: the
# old format (no db figures), another count's, and a partial set.
plain="$(grep -v "^$DB#" <<<"$timings")"
for n in 3 4; do
    deal "$n" "$plain" "$TMP/plain$n"
    once "timings without db slices" "$n" "$plain"
done
deal 4 "$timings" "$TMP/other"
[[ "$(cat "$TMP/other"/s*)" == "$(cat "$TMP/plain4"/s*)" ]] || note_fail "a 3-shard file's slices must not load a 4-shard deal"
deal 3 "$(grep -v "^$DB#3of3 " <<<"$heavy")" "$TMP/partial"
[[ "$(cat "$TMP/partial"/s*)" == "$(cat "$TMP/plain3"/s*)" ]] || note_fail "a partial set of db slices must be ignored"
level "$(loads "$TMP/plain4" 4 0 0 "$plain")" || note_fail "4 shards are not level: $(loads "$TMP/plain4" 4 0 0 "$plain")"

# The crowded cmd shard's seconds are scaled down; the others' stay as measured,
# shard 3's too, which ran 3.8 packages at once.
cmd="$(awk '$1 == "watchtower/cmd" { print $2 }' <<<"$timings")"
[[ "$cmd" -gt 1200 && "$cmd" -lt 1500 ]] || note_fail "cmd weighs $cmd, want its 2024 s scaled to about 1300"
grep -qx "watchtower/internal/workbenchfolders 263" <<<"$timings" || note_fail "an uncrowded shard's seconds must stay as measured"
while read -r p t; do
    grep -qx "$p $(awk -v t="$t" 'BEGIN { t = int(t + 0.5); print (t < 1) ? 1 : t }')" <<<"$timings" || note_fail "$p of shard 3 must weigh its measured $t s"
done < <(awk '$1 == "time" && $2 !~ /internal\/db$/ { print $2, $3 }' "$TMP/reports/shard.3of3.txt")
if grep -q "^$DB " <<<"$timings"; then note_fail "db is not dealt and must have no weight as a package"; fi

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
deal 3 "$(sed $'s/$/\r/' <<<"$timings")" "$TMP/crlf"
[[ "$(cat "$TMP/crlf"/s*)" == "$(cat "$TMP/after"/s*)" ]] || note_fail "CRLF line ends must give the same split"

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
refuses "shards with different timings" "was dealt to 2 of 3 shards, want 1"
refuses "shards with different timings" "was dealt to 0 of 3 shards, want 1"
bad_copy; rm "$BAD/shard.3of3.txt"
refuses "a missing report" "shard report 3of3 missing"
bad_copy; for k in 1 2; do cp "$BAD/shard.${k}of3.txt" "$BAD/shard.${k}of2.txt"; done
refuses "two sets of reports" "not one set"
# A 3-shard report left among 4 shards' ones.
bad_copy
rm "$BAD"/shard.*
cp "$TMP/reports/shard.1of3.txt" "$BAD/"
for k in 1 2 3 4; do : > "$BAD/shard.${k}of4.txt"; done
refuses "a stale report of another count" "shard report 2of3 missing"
# COVER_SHARDS: a whole set of another count, and a broken (empty) wiring.
BAD="$TMP/reports"
for want in 4 ""; do
    export COVER_SHARDS="$want"
    refuses "COVER_SHARDS='$want' over 3 reports" "are of 3 shard(s), expected '$want'"
done
export COVER_SHARDS=3
bash "$GATE" --shards "$TMP/reports" > /dev/null 2>&1 || note_fail "COVER_SHARDS=3 over 3 reports must pass"
unset COVER_SHARDS
BAD="$(fresh_dir)"
refuses "no reports" "no shard report files"
for k in 1 2 3; do : > "$BAD/shard.${k}of3.txt"; done
refuses "empty reports" "list no packages"
bad_copy; echo "tree watchtower/internal/extra" >> "$BAD/shard.1of3.txt"
refuses "different trees" "is in the package list of 1 of 3 shards"
# One report lists a package twice and another omits it: three lines in all.
bad_copy
echo "tree watchtower/cmd" >> "$BAD/shard.1of3.txt"
grep -vx "tree watchtower/cmd" "$TMP/reports/shard.2of3.txt" > "$BAD/shard.2of3.txt"
refuses "a package listed twice" "watchtower/cmd is listed twice in"

# A new figure is averaged with the old one.
again="$(COVER_TIMINGS="watchtower/internal/workbenchfolders 163" bash "$GATE" --shards "$TMP/reports" 2> /dev/null)" || true
grep -qx "watchtower/internal/workbenchfolders 213" <<<"$again" || note_fail "a new figure must be averaged with the old one"

# End to end: real shard runs (stubbed go) with one COVER_TIMINGS.
printf '%s\n' watchtower/cmd watchtower/internal/a watchtower/internal/cached "$DB" watchtower/internal/notests > "$TMP/pkgs"
: > "$TMP/thresholds"
old="watchtower/internal/a 11 watchtower/internal/cached 40 watchtower/internal/gone 9"
for k in 1 2 3; do
    out="$(COVER_TIMINGS="$old" COVER_REPORT=1 COVER_SHARD_EXTRA="2 1 3 1" SHARD=$k/3 COVER_OUT="$TMP/out" bash "$GATE" "$TMP/thresholds" 2>&1)" \
        || note_fail "shard $k failed: $out"
    case $k in 1) want="1040 s, plus 0 s" ;; 2) want="40 s, plus 1 s" ;; 3) want="14 s, plus 1 s" ;; esac
    [[ "$out" == *"shard $k/3 weighs $want of other steps; 2 of 4 weights measured"* ]] || note_fail "shard $k: expected 'weighs $want', got: $out"
done
grep -qhx "time watchtower/cmd 63" "$TMP/out"/shard.*.txt || note_fail "cmd's report must add up its six slices"
next="$(COVER_TIMINGS="$old" bash "$GATE" --shards "$TMP/out" 2> "$TMP/err")" || note_fail "end to end: --shards failed: $(cat "$TMP/err")"
# The stub's wall-clock is about nothing, so the measured figures are not pinned.
[[ "$(cut -d' ' -f1 <<<"$next" | tr '\n' ' ')" == "watchtower/cmd watchtower/internal/a watchtower/internal/cached $DB#1of3 $DB#2of3 $DB#3of3 " ]] \
    || note_fail "next timings: expected cmd, a, cached and db's slices (no notests, gone), got: $next"
grep -qx "watchtower/internal/cached 40" <<<"$next" || note_fail "a cached result must keep the old figure, got: $next"

# A db slice with no new seconds (cached) keeps its old figure.
BAD="$(fresh_dir)"
cp "$TMP/out"/shard.*.txt "$BAD/"
grep -v "^time $DB " "$TMP/out/shard.2of3.txt" > "$BAD/shard.2of3.txt"
grep -qx "$DB#2of3 77" <<<"$(COVER_TIMINGS="$DB#2of3 77" bash "$GATE" --shards "$BAD" 2> /dev/null)" \
    || note_fail "a cached db slice must keep the old figure"

# One cmd slice cached: cmd has no time, but its other slices' seconds are
# reported, count for its shard, and the shard is scaled as cmd's all the same.
touch "$TMP/cachedslice"
COVER_REPORT=1 SHARD=1/3 COVER_OUT="$TMP/cached" bash "$GATE" "$TMP/thresholds" > /dev/null 2>&1 || note_fail "a shard with a cached slice failed"
rm "$TMP/cachedslice"
[[ "$(grep -E '^(time|part) watchtower/cmd' "$TMP/cached/shard.1of3.txt")" == "part watchtower/cmd 52.5" ]] \
    || note_fail "a cached cmd slice: expected its five other slices as a part, got: $(cat "$TMP/cached/shard.1of3.txt")"
BAD="$(fresh_dir)"
printf '%s\n' "tree watchtower/cmd" "tree watchtower/internal/a" "ran watchtower/cmd" "ran watchtower/internal/a" \
    "wall 100" "part watchtower/cmd 100" "time watchtower/internal/a 600" > "$BAD/shard.1of1.txt"
# 700 s in 100 s of wall-clock is 7 at once: a weighs half its 600.
[[ "$(COVER_TIMINGS="watchtower/cmd 900" bash "$GATE" --shards "$BAD" 2> /dev/null | tr '\n' ' ')" == "watchtower/cmd 900 watchtower/internal/a 300 " ]] \
    || note_fail "a cached cmd slice: cmd must keep its weight and its shard be scaled"

# Without COVER_REPORT a shard writes no report; a red shard leaves none.
COVER_OUT="$TMP/plain" SHARD=1/3 bash "$GATE" "$TMP/thresholds" > /dev/null 2>&1 || note_fail "a plain shard failed"
[[ "$(ls "$TMP/plain")" == "watchtower_internal_db.1of3.cov" ]] || note_fail "a plain shard must write its db profile only"
# no_report <label> <thresholds>: the run fails, and an old report is gone.
no_report() {
    echo stale > "$TMP/out/shard.1of3.txt"
    if COVER_REPORT=1 COVER_OUT="$TMP/out" SHARD=1/3 bash "$GATE" "$2" > /dev/null 2>&1; then note_fail "$1: the shard must fail"; fi
    [[ ! -e "$TMP/out/shard.1of3.txt" ]] || note_fail "$1: the shard must leave no report"
}
# A malformed SHARD is no shard: it must not remove shard 1's good report.
echo good > "$TMP/out/shard.1of3.txt"
for bad in 1//3 1/3/3 9223372036854775808/1; do
    if COVER_REPORT=1 COVER_OUT="$TMP/out" SHARD=$bad bash "$GATE" "$TMP/thresholds" > /dev/null 2>&1; then note_fail "SHARD=$bad must fail"; fi
    [[ "$(cat "$TMP/out/shard.1of3.txt" 2> /dev/null)" == good ]] || note_fail "SHARD=$bad must leave shard 1/3's report alone"
done
echo "watchtower/cmd 101" > "$TMP/unmet"
no_report "no thresholds file" "$TMP/absent"
no_report "a threshold not met" "$TMP/unmet"
touch "$TMP/red"
no_report "a red test" "$TMP/thresholds"
touch "$TMP/nolist"
no_report "go list failed" "$TMP/thresholds"

# ci.yml: the timings are read once, in the gate job, and only main saves them.
job() { awk -v j="  $1:" '$0 == j { on = 1; print; next } on && /^  [a-z][a-z0-9-]*:$/ { exit } on' "$CI"; }
has() { grep -qF -- "$2" <<<"$(job "$1")" || note_fail "ci.yml's $1 job lacks: $2"; }
# shellcheck disable=SC2016 # GitHub expressions, verbatim
{
    has gate 'gotimings: ${{ steps.gotimings.outputs.timings }}'
    has gate 'restore-keys: go-test-timings-'
    has go-test 'COVER_TIMINGS: ${{ needs.gate.outputs.gotimings }}'
    has go-test 'COVER_REPORT: "1"'
    has go-test '      COVER_SHARD_EXTRA: "2 100 3 55"'
    has go-test 'name: Go Test (${{ matrix.shard }}/${{ strategy.job-total }})'
    has go-test 'run: make test-cover SHARD=${{ matrix.shard }}/${{ strategy.job-total }}'
    has go-test 'shards: ${{ strategy.job-total }}'
    has go-coverage '      COVER_SHARDS: ${{ needs.go-test.outputs.shards }}'
    has go-coverage 'COVER_TIMINGS: ${{ needs.gate.outputs.gotimings }}'
    has go-coverage './scripts/coverage-gate.sh --shards coverage-in > go-test-timings.txt'
    has go-coverage 'key: go-test-timings-${{ github.run_id }}-${{ github.run_attempt }}'
}
rm -f "$TMP/red" "$TMP/nolist"
# The matrix is the one place that names the shard count: 1..N, and
# COVER_SHARD_EXTRA names exactly the shards that run a step of their own.
matrix="$(job go-test | sed -n 's/^        shard: \[\(.*\)\]$/\1/p' | tr -d ' ')"
count="$(tr ',' '\n' <<<"$matrix" | wc -l | tr -d ' ')"
want="$(seq 1 "$count" | paste -sd, -)"
[[ "$count" -gt 1 && "$matrix" == "$want" ]] || note_fail "ci.yml's go-test matrix must be 1..N, got: $matrix"
extra="$(job go-test | sed -n 's/^      COVER_SHARD_EXTRA: "\(.*\)"$/\1/p')"
out="$(COVER_SHARD_EXTRA="$extra" SHARD="1/$count" bash "$GATE" --packages 2>&1)" || note_fail "ci.yml's COVER_SHARD_EXTRA does not fit $count shards: $out"
keys="$(awk '{ for (i = 1; i < NF; i += 2) print $i }' <<<"$extra" | sort)"
steps="$(job go-test | sed -n 's/^        if: matrix\.shard == \([0-9]*\)$/\1/p' | sort)"
[[ -n "$keys" && "$keys" == "$steps" ]] || note_fail "COVER_SHARD_EXTRA names shards '$keys', the steps run on '$steps'"
# The shard before the slash is a number or a ${{ }} expression with spaces.
if grep -qE '(SHARD=|Go Test \()(\$\{\{[^}]*\}\}|[^ /]*)/[0-9]' <<<"$(job go-test)"; then note_fail "ci.yml's go-test job must not spell the shard count out"; fi
if grep -q 'actions/cache' <<<"$(job go-test)"; then note_fail "a Go Test shard must not read a cache of its own"; fi
grep -A1 'name: Save Go Test timings' "$CI" | grep -F "if: github.event_name == 'push' && github.ref == 'refs/heads/main'" > /dev/null \
    || note_fail "only a push to main may save the timings"

# Every job needs the gate: a cache outage must neither fail nor hold it. A
# duplicate run (the check step's run=false) skips the restore.
gate_text() { job gate | awk -v head="      - $1" '$0 == head { on = 1; print; next } on && /^ *$/ { exit } on'; }
for head in "name: Restore Go Test timings" "id: gotimings"; do
    grep -qx '        continue-on-error: true' <<<"$(gate_text "$head")" || note_fail "the gate's '$head' step must have continue-on-error"
    grep -qxF "        if: steps.check.outputs.run != 'false'" <<<"$(gate_text "$head")" || note_fail "the gate's '$head' step must be skipped by run=false only"
done
order="$(job gate | grep -oE '^      - (id: (check|gotimings)|name: Restore Go Test timings)$' | sed 's/.*: //' | tr '\n' ',')"
[[ "$order" == "check,Restore Go Test timings,gotimings," ]] || note_fail "the gate must check for a duplicate run, then restore the timings, got: $order"
grep -qx '        timeout-minutes: 1' <<<"$(gate_text "name: Restore Go Test timings")" || note_fail "the gate's cache restore must have timeout-minutes: 1"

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
