#!/usr/bin/env bash
# Coverage gate: runs `go test ./...` with coverage and fails if any
# package listed in coverage.thresholds drops below its declared floor.
#
# Threshold file format (one entry per line, '#' starts a comment):
#   <full-package-path> <percent>
# Example:
#   watchtower/internal/harness/claude 80
#
# A package not listed is unconstrained. A package listed but absent
# from `go test` output (e.g. removed) is reported as a missing package
# and fails the gate so that thresholds stay in sync with the tree.
#
# SHARD=K/N (CI's go-test matrix) runs only the K-th of N
# disjoint package slices and checks only the thresholds of the packages it
# ran; a threshold naming no package of the tree fails shard 1. Every
# threshold is a per-package figure, so the N shards together are the same
# gate as one unsharded run. Without SHARD every package runs, as before.
# `scripts/coverage-gate.sh --packages` prints the whole packages SHARD
# selects.
#
# The split: packages dealt heaviest first, each to the shard with the least
# weight so far (ties to the lower shard), so watchtower/cmd, the heaviest, goes
# to the shard that starts lightest (COVER_SHARD_EXTRA plus db slice seconds,
# below; shard 1 when they start level). A package weighs, in this order: its seconds in
# COVER_TIMINGS ("<pkg> <whole seconds>" pairs, any whitespace between), its
# seconds in the static COVER_WEIGHTS list (cmd: CMD_WEIGHT), else
# COVER_WEIGHT_DEFAULT. Weights decide only the balance: a missing, partial or
# garbled COVER_TIMINGS still runs every package once. But every shard of one
# run must get the same COVER_TIMINGS, or a package runs twice or never. The
# same goes for COVER_SHARD_EXTRA ("<shard> <seconds>" pairs, wall-clock): what
# a CI job runs besides its packages, which its shard starts loaded with; a
# pair naming a shard outside 1..N fails every shard. A run without SHARD
# ignores it. A shard also starts
# loaded with its SPREAD_PKG slice's seconds ("<pkg>#<K>of<N>" pairs in
# COVER_TIMINGS), when there is one for each of the N slices.
#
# CI keeps COVER_TIMINGS current by itself (ci.yml): the gate job reads the
# newest timings from the cache once and hands the same text to every shard;
# each shard, with COVER_REPORT=1 and once its gate passed, writes
# COVER_OUT/shard.<K>of<N>.txt (the tree, the packages it was dealt, their
# seconds, its wall-clock; cmd's seconds are its slices added up, SPREAD_PKG's
# are this shard's slice); go-coverage runs `coverage-gate.sh --shards <dir>`
# over the N reports, which fails unless every package was dealt to exactly one
# shard and prints the next COVER_TIMINGS; a main push caches it. COVER_SHARDS,
# when set, is the N that --shards and --merge must find (ci.yml: the go-test
# matrix's size). A package with no new figure (e.g. a cached result) keeps its
# old one, one no longer in the tree is dropped, and a new figure is averaged
# with the old: shard 3 took 505 to 912 s on different
# runners within two days (2026-12-30/31).
#
# SPREAD_PKG (internal/db) is not dealt: every shard runs its K-th slice of
# the package's tests and writes the profile to COVER_OUT as
# <pkg>.<K>of<N>.cov, and `coverage-gate.sh --merge <dir>` (CI's go-coverage
# job, over every shard's profiles) merges them and checks the package's
# threshold. A shard does not check it.
#
# Go test time budget: after the deal check, --shards also names every package
# (every slice, for the sliced ones) that ran longer than COVER_BUDGET seconds
# in this run. go-test-budget.txt at the repo root lists the packages allowed
# more, and why; its header has the rules. `coverage-gate.sh --budget <file>`
# runs the same check over "<pkg> <seconds>" or "<pkg> <k>/<n> <seconds>" lines
# ("-" for seconds: none known), or over the output of `go test`: a line that
# starts with a package, or with "ok" or "FAIL" and a package, must parse, any
# other is passed over. It only warns, about a list it cannot use too: COVER_BUDGET_ENFORCE=1 (in ci.yml's go-coverage job)
# makes it fail. COVER_BUDGET_SPREAD: the slowest runner against the fastest; an
# entry is called removable only if it would fit on the slowest one.
# The seconds are go test's own "ok <pkg> <s>s": the test binary's run, without
# its build (but with a build a test itself starts). They are this run's, not
# averaged with the old weights, which would halve a jump; cmd's shard is scaled
# as for the weights.
#
# Compatible with bash 3.2 (macOS) — no associative arrays.

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
. "$ROOT/scripts/local-limits.sh"
LIST_ONLY=0
MERGE_DIR=""
SHARDS_DIR=""
BUDGET_FILE=""
if [[ "${1:-}" == "--packages" ]]; then
    LIST_ONLY=1
    shift
elif [[ "${1:-}" == "--merge" ]]; then
    MERGE_DIR="${2:?--merge needs a directory}"
    MERGE_DIR="$(cd "$MERGE_DIR" && pwd)"
    shift 2
elif [[ "${1:-}" == "--shards" ]]; then
    SHARDS_DIR="${2:?--shards needs a directory}"
    SHARDS_DIR="$(cd "$SHARDS_DIR" && pwd)"
    shift 2
elif [[ "${1:-}" == "--budget" ]]; then
    BUDGET_FILE="${2:?--budget needs a file}"
    if [[ ! -f "$BUDGET_FILE" ]]; then
        echo "coverage-gate: no timings file $BUDGET_FILE" >&2
        exit 2
    fi
    BUDGET_FILE="$(cd "$(dirname "$BUDGET_FILE")" && pwd)/$(basename "$BUDGET_FILE")"
    shift 2
fi
THRESHOLDS_FILE="${1:-$ROOT/coverage.thresholds}"
SHARD="${SHARD:-}"
COVER_OUT="${COVER_OUT:-$ROOT/coverage-out}"
COVER_REPORT="${COVER_REPORT:-}"
COVER_TIMINGS="${COVER_TIMINGS:-}"
COVER_SHARD_EXTRA="${COVER_SHARD_EXTRA:-}"
COVER_BUDGET="${COVER_BUDGET:-90}"
COVER_BUDGET_ENFORCE="${COVER_BUDGET_ENFORCE:-0}"
COVER_BUDGET_SPREAD="${COVER_BUDGET_SPREAD:-1.8}"
COVER_BUDGET_LIST="${COVER_BUDGET_LIST:-$ROOT/go-test-budget.txt}"
# For this script alone, not for the tests it runs.
export -n COVER_TIMINGS COVER_REPORT COVER_SHARD_EXTRA
REPORT=""
TEST_STATUS=0

cd "$ROOT"

if [[ -n "$SHARD" && -z "$MERGE_DIR$SHARDS_DIR$BUDGET_FILE" ]]; then
    if ! [[ "$SHARD" =~ ^([1-9][0-9]{0,2})/([1-9][0-9]{0,2})$ ]] || ((BASH_REMATCH[1] > BASH_REMATCH[2])); then
        echo "coverage-gate: SHARD must be K/N with 1 <= K <= N, got $SHARD" >&2
        exit 1
    fi
fi

# This shard's report for --shards. An earlier run's goes before anything else
# can fail; the new one is written at the very end, when the gate has passed.
if [[ -n "$COVER_REPORT" && -n "$SHARD" && $LIST_ONLY -eq 0 && -z "$MERGE_DIR$SHARDS_DIR$BUDGET_FILE" ]]; then
    REPORT="$COVER_OUT/shard.${SHARD%%/*}of${SHARD##*/}.txt"
    rm -f "$REPORT"
fi

if [[ ! -f "$THRESHOLDS_FILE" ]]; then
    echo "coverage-gate: threshold file not found: $THRESHOLDS_FILE" >&2
    exit 2
fi

# watchtower/cmd is most of the suite's wall-clock: 1 300+ tests, none
# t.Parallel (they share process-global state), so one go test process runs
# them back to back — measured 2026-10-14: ~7 min locally, 7-13 min on a CI
# runner, against ~1 min for every other package together. It runs instead as
# CMD_SHARDS go test processes over disjoint round-robin slices of its
# top-level test names, next to the rest of the tree; the slices' cover
# profiles are merged into the one percentage the gate checks. internal/db
# runs the same way (DB_SHARDS) when one process runs it all; it is CPU-bound
# on a 4-vCPU runner (316 s alone, 233 s as three slices on one, 2026-11-10),
# hence SPREAD_PKG across the shards. Six cmd slices, not four: on the Mac
# runners beside other work a fourth took 800-1 200 s (2026-12-21), up to the
# 20 min -timeout below, against ~260 s on a quiet one.
CMD_PKG=watchtower/cmd
CMD_SHARDS="${CMD_SHARDS:-6}"
SPREAD_PKG=watchtower/internal/db
DB_SHARDS="${DB_SHARDS:-3}"
# Packages a shard without cmd runs at once: 3.3-3.8 (five main runs,
# 2026-12-30/31, 4 vCPUs), so a wall-clock second is worth LANES package seconds.
LANES=3.5

# Merges cover profiles (stdin, "mode:" lines included) into go test's own
# "ok <pkg> … coverage: X% of statements" line: a block counts as covered
# when any profile ran it.
merged_line() {
    awk -v pkg="$1" -v n="$2" '
        /^mode:/ { next }
        { stmts[$1] = $2; if ($3 > 0) hit[$1] = 1 }
        END {
            for (b in stmts) { total += stmts[b]; if (b in hit) covered += stmts[b] }
            printf "ok  \t%s\t(%d shards)\tcoverage: %.1f%% of statements\n", pkg, n, total ? 100 * covered / total : 0
        }'
}

# Sets files and n to the one full set $1.<k>of<n>.$2, k = 1..n; $3 names it.
slice_set() {
    local k dir
    dir="$(dirname "$1")"
    files=("$1".*of*."$2")
    if [[ ! -f "${files[0]}" ]]; then
        echo "coverage-gate: no $3 files in $dir" >&2
        exit 1
    fi
    n="${files[0]##*of}"
    n="${n%."$2"}"
    # Set but empty is a broken wiring, not "no expectation".
    if [[ -n "${COVER_SHARDS+set}" && "$n" != "$COVER_SHARDS" ]]; then
        echo "coverage-gate: $3 files in $dir are of $n shard(s), expected '$COVER_SHARDS'" >&2
        exit 1
    fi
    for ((k = 1; k <= n; k++)); do
        if [[ ! -f "$1.${k}of$n.$2" ]]; then
            echo "coverage-gate: $3 ${k}of$n missing from $dir" >&2
            exit 1
        fi
    done
    if [[ ${#files[@]} -ne $n ]]; then
        echo "coverage-gate: $3 files in $dir are not one set of $n: ${files[*]}" >&2
        exit 1
    fi
}

# awk: reads COVER_TIMINGS into w; anything that is not a pair is skipped.
# shellcheck disable=SC2016
TIMINGS_AWK='
    function load_timings(w,    s, t, nt, j) {
        s = ENVIRON["COVER_TIMINGS"]
        gsub(/[ \t\r\n\v\f]+/, " ", s)
        nt = split(s, t, " ")
        for (j = 1; j < nt; j++)
            if (t[j] ~ /^watchtower/ && t[j + 1] ~ /^[1-9][0-9]*$/ && length(t[j + 1]) <= 6) { w[t[j]] = t[j + 1] + 0; j++ }
    }'

# Reads go-test-budget.txt: its entries into BUDGET_ALLOWED ("<pkg> <seconds>"
# lines), what is wrong with it into BUDGET_ERRORS (one line each).
budget_list() {
    local line pkg secs reason why nr=0 seen=" "
    BUDGET_ALLOWED=""
    BUDGET_ERRORS=""
    if [[ ! -f "$COVER_BUDGET_LIST" || ! -r "$COVER_BUDGET_LIST" ]]; then
        BUDGET_ERRORS="cannot read the budget list $COVER_BUDGET_LIST"$'\n'
        return
    fi
    while IFS= read -r line || [[ -n "$line" ]]; do
        nr=$((nr + 1))
        line="${line%$'\r'}"
        pkg="" secs="" reason="" why=""
        read -r pkg secs reason <<<"$line" || true
        if [[ -z "$pkg" || "$pkg" == "#"* ]]; then continue; fi
        if ! [[ "$pkg" =~ ^watchtower(/[A-Za-z0-9_.-]+)*$ && "$secs" =~ ^[1-9][0-9]{0,4}$ && -n "$reason" ]]; then
            why="want '<package> <whole seconds> <reason>', got: $line"
        elif [[ "$seen" == *" $pkg "* ]]; then
            why="$pkg is listed twice"
        elif ((secs <= COVER_BUDGET)); then
            why="$pkg is allowed $secs s, which is not above the general $COVER_BUDGET s"
        elif ! compgen -G "$ROOT${pkg#watchtower}/*_test.go" > /dev/null; then
            why="$pkg is no package with tests in the tree; remove the line"
        fi
        if [[ -n "$why" ]]; then
            BUDGET_ERRORS="$BUDGET_ERRORS${COVER_BUDGET_LIST##*/} line $nr: $why"$'\n'
        fi
        seen="$seen$pkg "
        BUDGET_ALLOWED="$BUDGET_ALLOWED$pkg $secs"$'\n'
    done < "$COVER_BUDGET_LIST" || BUDGET_ERRORS="${BUDGET_ERRORS}cannot read the budget list $COVER_BUDGET_LIST"$'\n'
}

# The budget cannot be checked, for the reasons in $1 (one per line): says so.
# Only the enforced check fails (2); a warning must not cost main its timings, so
# no command here or in the check may end the script.
budget_skip() {
    local first="${1%%$'\n'*}" level=warning
    if [[ "$COVER_BUDGET_ENFORCE" == 1 ]]; then level=error; fi
    printf '%s\n' "$1" | sed -e '/^$/d' -e 's/^/coverage-gate: /' || printf 'coverage-gate: %s\n' "$1"
    echo "go test budget: check skipped, NOTHING was judged"
    if [[ "${GITHUB_ACTIONS:-}" == true ]]; then echo "::$level title=Go test time budget::budget check skipped: $first"; fi
    budget_summary <<<"Check skipped, nothing was judged: $first" || echo "coverage-gate: could not make the step summary"
    if [[ "$COVER_BUDGET_ENFORCE" == 1 ]]; then return 2; fi
}

# Adds stdin to the GitHub step summary, if there is one. It reads all of it
# first: leaving early would end the writer by SIGPIPE, and so the check.
budget_summary() {
    local text
    text="$(cat)" || return 1
    if [[ -z "${GITHUB_STEP_SUMMARY:-}" ]]; then return 0; fi
    printf '### Go test time budget (%s s per package)\n\n%s\n' "$COVER_BUDGET" "$text" 2> /dev/null >> "$GITHUB_STEP_SUMMARY" \
        || echo "coverage-gate: could not write the step summary"
}

# The budget check over the file $1 (--budget's format; --shards adds
# "raw=<seconds>" where it scaled them). It fails only with
# COVER_BUDGET_ENFORCE=1; then also when it judged nothing, if $2 is "shards":
# a report without seconds must not switch the budget off. ANNOTATION_CAP:
# GitHub shows a step's first 10.
ANNOTATION_CAP=10
budget_check() {
    local verdicts list wrong="" level=warning
    if ! [[ "$COVER_BUDGET" =~ ^[1-9][0-9]{0,4}$ ]]; then wrong="COVER_BUDGET must be whole seconds, got '$COVER_BUDGET'"$'\n'; fi
    if ! [[ "$COVER_BUDGET_ENFORCE" =~ ^[01]$ ]]; then wrong="${wrong}COVER_BUDGET_ENFORCE must be 0 or 1, got '$COVER_BUDGET_ENFORCE'"$'\n'; fi
    if ! [[ "$COVER_BUDGET_SPREAD" =~ ^[1-9][0-9]?(\.[0-9]+)?$ ]]; then wrong="${wrong}COVER_BUDGET_SPREAD must be a number from 1, got '$COVER_BUDGET_SPREAD'"$'\n'; fi
    if [[ -n "$wrong" ]]; then
        budget_skip "$wrong"
        return
    fi
    budget_list
    if [[ -n "$BUDGET_ERRORS" ]]; then
        budget_skip "$BUDGET_ERRORS"
        return
    fi
    list="${COVER_BUDGET_LIST##*/}"
    if [[ "$COVER_BUDGET_ENFORCE" == 1 ]]; then level=error; fi
    # One tab-separated verdict per line: kind, seconds, name, limit, note on the
    # seconds. A limit is compared at the 0.1 s the figure is printed with, and
    # exactly the limit is within it; "removable" is worked out unrounded. A
    # sliced package's added-up seconds say nothing about a slice: not judged
    # ("whole"). Nor is a slice the file lacks. Only a line that starts with a
    # package, or with "ok" or "FAIL" and a package, must parse ("bad" if not);
    # any other, and go test's coverage-only line of a package without tests, is
    # passed over.
    if ! verdicts="$(ALLOWED="$BUDGET_ALLOWED" LC_ALL=C awk -v budget="$COVER_BUDGET" -v spread="$COVER_BUDGET_SPREAD" -v sliced=" $CMD_PKG $SPREAD_PKG " '
        BEGIN {
            OFS = "\t"
            na = split(ENVIRON["ALLOWED"], a, /[ \n]+/)
            for (i = 1; i < na; i += 2) limit[a[i]] = a[i + 1] + 0
        }
        function bad() { print "bad", 0, "line " FNR, 0, "" }
        { sub(/\r$/, "") }
        !($1 ~ /^watchtower(\/[A-Za-z0-9_.-]+)*$/ || (($1 == "ok" || $1 == "FAIL") && $2 ~ /^watchtower(\/|$)/)) { next }
        /^\t[^ \t]+[ \t]+coverage: 0\.0% of statements$/ { next }
        {
            nf = NF; raw = ""; p = $1; slice = ""
            if ($nf ~ /^raw=/) {
                raw = substr($nf, 5); nf--
                if (raw !~ /^[0-9]+(\.[0-9]+)?$/) { bad(); next }
                raw = sprintf("%.1f", raw)
            }
            if (p == "ok" || p == "FAIL") { # go test: ok <pkg> <seconds>s|(cached) ...
                p = $2; v = $3
                if (v == "(cached)" || $0 ~ /\[(build|setup) failed\]$/) v = "-"
                else if (v !~ /s$/) { bad(); next }
            } else {
                if (nf < 2 || nf > 3) { bad(); next }
                v = $nf
                if (nf == 3) slice = $2
            }
            if (v ~ /^[0-9.]+s$/) v = substr(v, 1, length(v) - 1)
            if (p !~ /^watchtower(\/[A-Za-z0-9_.-]+)*$/ || v !~ /^(-|[0-9]+(\.[0-9]+)?)$/) { bad(); next }
            name = p
            if (slice != "") {
                split(slice, kn, "/")
                if (slice !~ /^[1-9][0-9]?[0-9]?\/[1-9][0-9]?[0-9]?$/ || kn[1] + 0 > kn[2] + 0) { bad(); next }
                name = p " slice " slice
                sets[p, kn[2]] = 1; have[p, kn[2], kn[1]] = 1
            }
            seen[p] = 1
            if (v == "-") { print "none", 0, name, 0, ""; gap[p] = 1; next }
            if (slice == "" && index(sliced, " " p " ")) { print "whole", 0, name, 0, ""; gap[p] = 1; next }
            s = sprintf("%.1f", v) + 0
            note = (raw != "") ? " (" raw " s in a crowded shard, scaled)" : ""
            if (!(p in most) || v + 0 > most[p]) { most[p] = v + 0; mnote[p] = note }
            max = (p in limit) ? limit[p] : budget
            print (s > max) ? "over" : "ok", sprintf("%.1f", s), name, max, note
        }
        END {
            for (i in sets) {
                split(i, pn, SUBSEP)
                for (k = 1; k <= pn[2] + 0; k++)
                    if (!((pn[1], pn[2], k) in have)) { print "none", 0, pn[1] " slice " k "/" pn[2], 0, ""; gap[pn[1]] = 1 }
            }
            for (p in limit) {
                if (!(p in seen)) print "none", 0, p, 0, ""
                else if (!(p in gap) && most[p] * spread <= budget + 0.000001) print "stale", sprintf("%.1f", most[p]), p, limit[p], mnote[p]
            }
        }' "$1" | LC_ALL=C sort -t "$(printf '\t')" -k2,2nr -k3,3)"; then
        budget_skip "the check itself failed"
        return
    fi
    if ! LC_ALL=C awk -F '\t' -v budget="$COVER_BUDGET" -v spread="$COVER_BUDGET_SPREAD" -v list="$list" -v level="$level" \
        -v cap="$([[ "${GITHUB_ACTIONS:-}" == true ]] && echo "$ANNOTATION_CAP" || echo 0)" '
        $1 == "over" || $1 == "ok" { judged++ }
        $1 == "over" {
            what = "budget"; if ($4 != budget) what = "allowed by " list
            msg = $3 " took " $2 " s" $5 ", over the " $4 " s " what
            print "go test budget: " msg
            if (++over <= cap) notes = notes "::" level " title=Go test time budget::" msg "\n"
        }
        $1 == "stale" { stale++; print "go test budget: " $3 " took " $2 " s" $5 ", within the general " budget " s even on a " spread " times slower runner: remove it from " list }
        $1 == "none" { gaps++; names = names (gaps > 1 ? ", " : "") $3 }
        $1 == "whole" { whole++; wholes = wholes (whole > 1 ? ", " : "") $3 }
        $1 == "bad" { bad++; print "go test budget: the timings have " $3 " that is not \"<package> [<k>/<n>] <seconds>\" or an \"ok\" or \"FAIL\" line of go test; not judged" }
        END {
            printf "%s", notes
            if (gaps) print "go test budget: NOT judged, no seconds in this run (a cached result?) for " gaps ": " names
            if (whole) print "go test budget: NOT judged, budgeted per slice and given as a whole package: " wholes
            mode = (level == "error") ? "enforced" : "warning only"
            if (!judged) {
                why = sprintf("%d without seconds%s, %d lines unreadable", gaps, whole ? ", " whole " whole instead of per slice" : "", bad)
                if (cap) print "::warning title=Go test time budget::nothing was judged: " why
                print "go test budget: NOTHING was judged: " why " (" mode ")"
            } else printf "go test budget: %d of %d packages and slices over, %d to remove from %s, %d not judged, %d lines unreadable (%s)\n", \
                over, judged, stale, list, gaps + whole, bad, mode
        }' <<<"$verdicts"; then
        budget_skip "printing the verdicts failed"
        return
    fi
    LC_ALL=C awk -F '\t' -v list="$list" '
        $1 == "over" || $1 == "ok" { judged++ }
        $1 == "over" || $1 == "stale" {
            if (!rows++) print "| Package | Seconds | Allowed | |\n|---|---:|---:|---|"
            print "| " $3 " | " $2 $5 " | " $4 " | " ($1 == "over" ? "over" : "remove from " list) " |"
        }
        $1 == "none" { gaps++ }
        $1 == "whole" { whole++ }
        $1 == "bad" { bad++ }
        END {
            if (!judged) print "Nothing was judged."
            else if (!rows) print "Nothing over."
            if (gaps + whole + bad) printf "\nNot judged: %d without seconds, %d whole instead of per slice, %d unreadable lines (see the log).\n", gaps, whole, bad
        }' <<<"$verdicts" | budget_summary || echo "coverage-gate: could not make the step summary"
    if [[ "$COVER_BUDGET_ENFORCE" == 1 && "${2:-}" == shards ]] && ! grep -qE '^(over|ok)' <<<"$verdicts"; then return 2; fi
    if [[ "$COVER_BUDGET_ENFORCE" == 1 ]] && grep -qE '^(over|stale|bad)' <<<"$verdicts"; then return 1; fi
}

if [[ -n "$BUDGET_FILE" ]]; then
    budget_check "$BUDGET_FILE"
    exit 0
fi

if [[ -n "$SHARDS_DIR" ]]; then
    slice_set "$SHARDS_DIR/shard" txt "shard report"
    # Every report lists the same tree, and each package of it was dealt to one
    # shard (SPREAD_PKG to none: its slices are --merge's to check).
    # Only the seconds of cmd's shard are scaled down to LANES at once: with cmd's
    # slices beside the other packages it runs 5.4-6.4 at once, so its raw
    # seconds count almost double. The other shards' stay as measured. A "part"
    # line has seconds that count for the shard alone, not as a weight.
    # After the timings and a line "budget" come the budget's own figures: every
    # package's of this run, a sliced one's per slice, "-" where a package that has
    # tests reported none. No temporary file: one that cannot be written must not
    # cost the timings.
    OUTPUT="$(COVER_TIMINGS="$COVER_TIMINGS" LC_ALL=C awk -v lanes="$LANES" -v cmd="$CMD_PKG" -v n="$n" -v spread="$SPREAD_PKG" "$TIMINGS_AWK"'
        FNR == 1 { f++ }
        $1 == "tree" {
            if ((f, $2) in listed) bad($2 " is listed twice in " FILENAME)
            listed[f, $2] = 1
            if (!($2 in tree)) order[++m] = $2
            tree[$2]++
        }
        $1 == "ran" && $2 == cmd { crowded = f }
        $1 == "ran" { ran[$2]++; if (!($2 in tree)) order[++m] = $2 }
        $1 == "time" { secs[$2] = $3; from[$2] = f; total[f] += $3 }
        $1 == "time" && $2 == spread && n > 1 {
            k = FILENAME; sub(/.*shard\./, "", k); sub(/of.*/, "", k)
            slice[k + 0] = $3; slicef[k + 0] = f
        }
        $1 == "part" { total[f] += $3 }
        $1 == "wall" { wall[f] = $2 }
        $1 == "none" { untested[$2] = 1 }
        $1 == "slice" { split($3, kn, "/"); slices[$2] = kn[2] + 0; took[$2, kn[1] + 0] = $4; at[$2, kn[1] + 0] = f }
        function scale(f) { return (f == crowded && wall[f] > 0 && total[f] > lanes * wall[f]) ? lanes * wall[f] / total[f] : 1 }
        function figure(s, f) { return (s ~ /^[0-9]+(\.[0-9]+)?$/) ? s * scale(f) (scale(f) == 1 ? "" : " raw=" s) : "-" }
        function unit(p,    k) {
            if (p in slices) for (k = 1; k <= slices[p]; k++) print p, k "/" slices[p], figure(took[p, k], at[p, k])
            else if (p in secs) print p, figure(secs[p], from[p])
            else if (!(p in untested)) print p, "-"
        }
        function bad(msg) { print "coverage-gate: " msg > "/dev/stderr"; failed = 1 }
        # The next figure of key, measured as s seconds in report file rf.
        function next_secs(key, s, rf) {
            s *= scale(rf)
            if (key in w) s = (s + w[key]) / 2
            s = int(s + 0.5)
            return (s < 1) ? 1 : s
        }
        END {
            if (m == 0) bad("the shard reports list no packages")
            load_timings(w)
            for (i = 1; i <= m; i++) {
                p = order[i]
                if (tree[p] + 0 != n) { bad(p " is in the package list of " tree[p] + 0 " of " n " shards"); continue }
                want = (p == spread && n > 1) ? 0 : 1
                if (ran[p] + 0 != want) bad(p " was dealt to " ran[p] + 0 " of " n " shards, want " want)
            }
            if (failed) exit 1
            for (i = 1; i <= m; i++) {
                p = order[i]
                if (p == spread && n > 1) continue
                if (p in secs) print p, next_secs(p, secs[p], from[p])
                else if (p in w) print p, w[p]
            }
            # SPREAD_PKG has a figure per slice, keyed by N too: another N
            # slices the tests differently.
            if (n > 1 && (spread in tree)) for (k = 1; k <= n; k++) {
                key = spread "#" k "of" n
                if (k in slice) print key, next_secs(key, slice[k], slicef[k])
                else if (key in w) print key, w[key]
            }
            print "budget\n#"
            for (i = 1; i <= m; i++) unit(order[i])
        }' "${files[@]}")"
    OUTPUT=$'\n'"$OUTPUT"
    TIMINGS="${OUTPUT%%$'\nbudget\n'*}"
    if [[ -n "$TIMINGS" ]]; then printf '%s\n' "${TIMINGS#$'\n'}"; fi
    echo "coverage-gate: every package was dealt to exactly one of $n shard(s)" >&2
    budget_check <(printf '%s\n' "${OUTPUT#*$'\nbudget\n'}") shards >&2 # stdout is the timings
    exit 0
fi

if [[ -n "$MERGE_DIR" ]]; then
    slice_set "$MERGE_DIR/$(echo "$SPREAD_PKG" | tr '/' '_')" cov "$SPREAD_PKG slice"
    MY_PKGS="$SPREAD_PKG"
    OUTPUT="$(cat "${files[@]}" | merged_line "$SPREAD_PKG" "$n")"
else

# The weights without COVER_TIMINGS, or for a package it lacks.
# CI seconds per package (go-test log, 2026-11-18, the unsharded run on the
# owner's Mac runner, GOMAXPROCS=8: "ok <pkg> <s>s"; packages under 15 s take
# the default, their median rounded up). CMD_WEIGHT is cmd's share in the same
# units: the seconds of its slices added up (4 x ~260 s when it ran as four, the
# way the other packages' seconds add up as they share -p). Only the balance
# hangs on it. It is the heaviest, dealt first: to the shard with the lightest
# db slice seconds plus COVER_SHARD_EXTRA, ties to the lower one (2026-11-19 on
# the Mac: ~250 s of test step in each of the three shards).
CMD_WEIGHT=1040
COVER_WEIGHTS="workbenchcheck 118 sessioncleanup 113 automations 104 workbenchgit 94 transporttest 90 hub/adopt 89 daemon 87 tools 74 sessionreport 67 diagnostics 57 devpack 45 agentreport 44 chat 40 sessionstart 40 kb 39 harness/codex 39 hub/switcher 38 hub 36 hub/slices/sources 35 agentlog 34 coach 34 hub/actions 34 memory 31 reviewdiff 29 ai 27 hub/actions/handlers 24 sync 21 reviewmap 17 chatengine 17 ideas 16 confluenceedit 16 digest 15"
COVER_WEIGHT_DEFAULT=3

ALL_PKGS="$(go list ./...)"
if [[ -z "$ALL_PKGS" ]]; then
    echo "coverage-gate: go list ./... listed no packages" >&2
    exit 1
fi
MY_PKGS="$(echo "$ALL_PKGS" | COVER_TIMINGS="$COVER_TIMINGS" awk -v extra="$COVER_SHARD_EXTRA" -v lanes="$LANES" -v quiet="$LIST_ONLY" -v shard="$SHARD" -v cmd="$CMD_PKG" -v cmdw="$CMD_WEIGHT" -v spread="$SPREAD_PKG" -v weights="$COVER_WEIGHTS" -v dflt="$COVER_WEIGHT_DEFAULT" "$TIMINGS_AWK"'
    { pkgs[NR] = $0 }
    END {
        if (shard == "") { for (i = 1; i <= NR; i++) print pkgs[i]; exit }
        split(shard, kn, "/")
        k = kn[1] + 0; n = kn[2] + 0
        nx = split(extra, xs, " ")
        for (j = 1; j <= nx; j += 2) {
            if (xs[j] !~ /^[1-9][0-9]*$/ || xs[j] + 0 > n || xs[j + 1] !~ /^([0-9]+([.][0-9]*)?|[.][0-9]+)$/) {
                print "coverage-gate: COVER_SHARD_EXTRA must be \"<shard 1.." n "> <seconds>\" pairs, got: " extra > "/dev/stderr"
                exit 1
            }
        }
        if (n == 1) { for (i = 1; i <= NR; i++) print pkgs[i]; exit }
        nw = split(weights, ws, " ")
        for (j = 1; j < nw; j += 2) w["watchtower/internal/" ws[j]] = ws[j + 1] + 0
        w[cmd] = cmdw
        load_timings(measured)
        for (j = 1; j <= nx; j += 2) {
            load[xs[j] + 0] += xs[j + 1] * lanes
            if (xs[j] + 0 == k) other += xs[j + 1]
        }
        # SPREAD_PKG slices: all N figures or none, else the shards with one
        # would look heavier than those without.
        for (s = 1; s <= n; s++) if ((spread "#" s "of" n) in measured) slices++
        if (slices == n) for (s = 1; s <= n; s++) load[s] += measured[spread "#" s "of" n]
        # Heaviest first; equal weights keep go list order (stable insertion).
        m = 0
        for (i = 1; i <= NR; i++) {
            p = pkgs[i]
            if (p == spread) continue
            pw = dflt
            if (p in measured) { pw = measured[p]; nm++ } else if (p in w) pw = w[p]
            for (j = m; j > 0 && wt[j] < pw; j--) { order[j + 1] = order[j]; wt[j + 1] = wt[j] }
            order[j + 1] = p; wt[j + 1] = pw; m++
        }
        for (i = 1; i <= m; i++) {
            best = 1
            for (s = 2; s <= n; s++) if (load[s] < load[best]) best = s
            load[best] += wt[i]
            if (best == k) { print order[i]; own += wt[i] }
        }
        if (quiet) exit
        db = (slices == n) ? "; " spread " slice " measured[spread "#" k "of" n] " s" : ""
        printf "coverage-gate: shard %s weighs %d s, plus %d s of other steps; %d of %d weights measured%s\n", shard, own, other, nm, m, db > "/dev/stderr"
    }')"

# A list is searched with `grep -q … <<<"$LIST"`, never `echo "$LIST" | grep -q`:
# grep leaves at the first match (awk at its exit), echo may then die of SIGPIPE
# on a loaded machine, and under pipefail the package that is there reads as
# missing.

# This shard's slice of SPREAD_PKG ("K N"), when the run is sharded.
SPREAD_SLICE=""
if [[ -n "$SHARD" && "${SHARD##*/}" != 1 ]] && grep -qxF -- "$SPREAD_PKG" <<<"$ALL_PKGS"; then
    SPREAD_SLICE="${SHARD%%/*} ${SHARD##*/}"
fi

if [[ $LIST_ONLY -eq 1 ]]; then
    if [[ -n "$MY_PKGS" ]]; then echo "$MY_PKGS"; fi
    exit 0
fi
if [[ -z "$MY_PKGS" && -z "$SPREAD_SLICE" ]]; then
    echo "coverage-gate: shard $SHARD has no packages" >&2
    exit 1
fi

# The packages run as slices here ("pkg:slices:only" words, only = the one
# slice index this run takes, or "all"), and the rest.
MY_SPLITS=""
REST_PKGS="$MY_PKGS"
for spec in "$CMD_PKG:$CMD_SHARDS" "$SPREAD_PKG:$DB_SHARDS"; do
    pkg="${spec%%:*}"
    if grep -qxF -- "$pkg" <<<"$MY_PKGS"; then
        MY_SPLITS="$MY_SPLITS $spec:all"
        REST_PKGS="$(echo "$REST_PKGS" | grep -vxF "$pkg" || true)"
    fi
done
if [[ -n "$SPREAD_SLICE" ]]; then
    read -r sk sn <<< "$SPREAD_SLICE"
    MY_SPLITS="$MY_SPLITS $SPREAD_PKG:$sn:$((sk - 1))"
    mkdir -p "$COVER_OUT"
    # Only this slice's own profile: other shards' (and other files) stay.
    rm -f "$COVER_OUT/$(echo "$SPREAD_PKG" | tr '/' '_').${sk}of$sn.cov"
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

slice_dir() { echo "$WORK/split-$(echo "$1" | tr '/' '_')"; }
# Whether slice $2 of spec $1 runs here.
runs_slice() { local only="${1##*:}"; [[ "$only" == all || "$only" == "$2" ]]; }

for spec in $MY_SPLITS; do
    pkg="${spec%%:*}"
    dir="$(slice_dir "$pkg")"
    mkdir -p "$dir"
    # Also compiles the cover-instrumented test binary once, so the slices
    # below reuse it from the build cache instead of each compiling it.
    if ! go test -cover -list '.*' "$pkg" > "$dir/list" 2>&1; then
        cat "$dir/list"
        echo "coverage-gate: listing $pkg tests failed — see output above" >&2
        exit 1
    fi
    grep -E '^(Test|Fuzz|Example)' "$dir/list" > "$dir/names" || true
    if [[ ! -s "$dir/names" ]]; then
        echo "coverage-gate: no tests listed in $pkg" >&2
        exit 1
    fi
done

# -timeout 20m: with coverage on a CI runner, unsharded watchtower/cmd took
# ~595-601 s, right at go test's default 10m per-package limit.
pids=()
SECONDS=0
if [[ -n "$REST_PKGS" ]]; then
    # shellcheck disable=SC2086 # one word per package
    go test $REST_PKGS -cover -timeout 20m > "$WORK/rest.log" 2>&1 &
    pids+=($!)
fi
for spec in $MY_SPLITS; do
    pkg="${spec%%:*}"
    n="${spec#*:}"
    n="${n%%:*}"
    dir="$(slice_dir "$pkg")"
    for ((i = 0; i < n; i++)); do
        runs_slice "$spec" "$i" || continue
        run="^($(awk -v n="$n" -v i="$i" 'NR % n == i' "$dir/names" | paste -sd'|' -))\$"
        go test "$pkg" -run "$run" -coverprofile "$dir/$i.cov" -timeout 20m > "$dir/$i.log" 2>&1 &
        pids+=($!)
    done
done

# Capture without letting `set -e` abort before the output is printed: a
# failing test used to kill the script right here, leaving CI with a bare
# "Error 1" and no indication of WHICH test failed.
TEST_STATUS=0
for pid in "${pids[@]}"; do
    wait "$pid" || TEST_STATUS=$?
done
WALL=$SECONDS

# The slices' own "ok <pkg>" lines are renamed so the parse below sees only
# the merged figure. A run with one slice of a package (SPREAD_PKG on a shard)
# prints no figure for it: it hands the profile on to --merge.
OUTPUT="$(
    if [[ -n "$REST_PKGS" ]]; then cat "$WORK/rest.log"; fi
    for spec in $MY_SPLITS; do
        pkg="${spec%%:*}"
        n="${spec#*:}"
        n="${n%%:*}"
        dir="$(slice_dir "$pkg")"
        for ((i = 0; i < n; i++)); do
            runs_slice "$spec" "$i" || continue
            shard="$pkg[shard $((i + 1))/$n]"
            sed -e "s|^ok\([[:space:]]*\)$pkg\([[:space:]]\)|ok\1$shard\2|" \
                -e "s|^FAIL\([[:space:]]*\)$pkg\([[:space:]]\)|FAIL\1$shard\2|" "$dir/$i.log"
        done
        if [[ $TEST_STATUS -eq 0 ]]; then
            if [[ "${spec##*:}" == all ]]; then
                cat "$dir"/*.cov | merged_line "$pkg" "$n"
            else
                only="${spec##*:}"
                cp "$dir/$only.cov" "$COVER_OUT/$(echo "$pkg" | tr '/' '_').$((only + 1))of$n.cov"
            fi
        fi
    done
)"
fi
echo "$OUTPUT"
if [[ -z "$MERGE_DIR" && $TEST_STATUS -ne 0 ]]; then
    echo "coverage-gate: go test failed (exit $TEST_STATUS) — see output above" >&2
    exit "$TEST_STATUS"
fi

# A threshold is this run's when its package ran here (whole), or — in shard
# 1 and in the unsharded run — when the tree has no such package, so that
# "missing from go test output" failure below fires exactly once.
owns_threshold() {
    if grep -qxF -- "$1" <<<"$MY_PKGS"; then return 0; fi
    if [[ -z "$MERGE_DIR" ]] && [[ -z "$SHARD" || "${SHARD%%/*}" == 1 ]] && ! grep -qxF -- "$1" <<<"$ALL_PKGS"; then return 0; fi
    return 1
}

# Distil per-package coverage into a "pkg pct" stream.
ACTUAL=$(echo "$OUTPUT" | awk '
    /^ok[[:space:]]/ {
        pkg = $2
        for (i = 3; i <= NF; i++) {
            if ($i == "coverage:") {
                val = $(i+1)
                gsub(/%/, "", val)
                if (val ~ /^[0-9.]+$/) {
                    print pkg, val
                }
                next
            }
        }
    }
')

lookup_actual() {
    local pkg="$1"
    awk -v p="$pkg" '$1 == p { print $2; exit }' <<<"$ACTUAL"
}

failed=0
checked=0

while IFS= read -r raw_line; do
    line="${raw_line%%#*}"
    line="$(echo "$line" | tr -s '\t ' '  ')"
    line="${line# }"
    line="${line% }"
    [[ -z "$line" ]] && continue

    pkg="$(echo "$line" | awk '{print $1}')"
    threshold="$(echo "$line" | awk '{print $2}')"
    if [[ -z "$pkg" || -z "$threshold" ]]; then
        echo "coverage-gate: bad threshold line: $raw_line" >&2
        failed=1
        continue
    fi
    owns_threshold "$pkg" || continue

    actual="$(lookup_actual "$pkg")"
    if [[ -z "$actual" ]]; then
        echo "coverage-gate: ✗ $pkg listed in thresholds but missing from go test output" >&2
        failed=1
        continue
    fi

    checked=$((checked + 1))

    # Use awk for floating-point comparison.
    if awk -v a="$actual" -v t="$threshold" 'BEGIN { exit !(a < t) }'; then
        echo "coverage-gate: ✗ $pkg coverage ${actual}% < threshold ${threshold}%" >&2
        failed=1
    else
        echo "coverage-gate: ✓ $pkg ${actual}% (≥ ${threshold}%)"
    fi
done < "$THRESHOLDS_FILE"

if [[ $failed -ne 0 ]]; then
    echo
    echo "coverage-gate: FAILED — see ✗ entries above." >&2
    echo "If a package's threshold is no longer realistic, edit $THRESHOLDS_FILE." >&2
    exit 1
fi

# The report. A cached result has no seconds; one slice without them voids the
# package's time, and the other slices' seconds are its "part". For the budget:
# each slice's own seconds ("-" when cached), and "none" for a package without
# test files, so that any other package without seconds shows as a gap.
if [[ -n "$REPORT" ]]; then
    mkdir -p "$COVER_OUT"
    {
        sed 's/^/tree /' <<<"$ALL_PKGS"
        if [[ -n "$MY_PKGS" ]]; then sed 's/^/ran /' <<<"$MY_PKGS"; fi
        echo "wall $WALL"
        LC_ALL=C awk -F '\t' '
            ($1 == "" && $3 == "" && $4 ~ /^coverage: 0/) || /^\?.*\[no test files\]/ { print "none", $2; next }
            /^ok/ {
                p = $2
                if ($3 ~ /^\([0-9]+ shards\)$/) next # merged_line
                if (match(p, /\[shard [0-9]+\/[0-9]+\]/)) {
                    k = substr(p, RSTART + 7, RLENGTH - 8)
                    p = substr(p, 1, RSTART - 1)
                    print "slice", p, k, ($3 ~ /^[0-9.]+s$/) ? substr($3, 1, length($3) - 1) : "-"
                }
                if ($3 ~ /^[0-9.]+s$/) sum[p] += $3; else void[p] = 1
            }
            END { for (p in sum) print (p in void) ? "part" : "time", p, sum[p] }' <<<"$OUTPUT"
    } > "$REPORT"
fi

echo
echo "coverage-gate: PASSED ($checked package(s) checked)."
