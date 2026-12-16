#!/bin/bash
# Tests for scripts/ci-runner/setup-mac-runner.sh's argument handling. Only
# --help and arguments the script refuses are run: each case stops before
# the platform checks, gh and sudo, so nothing on the machine changes.
#
# Covers:
#   - --help documents --org and --runnergroup and exits 0
#   - --org / --runnergroup / --repo without a value → refused
#   - --runnergroup without --org → refused
#   - --repo that is not OWNER/NAME, --org with a slash → refused
#   - an unknown argument → refused
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
SETUP="$SCRIPT_DIR/../ci-runner/setup-mac-runner.sh"

FAILURES=0
note_fail() {
    echo "FAIL: $1"
    FAILURES=$((FAILURES + 1))
}

if ! bash -n "$SETUP"; then
    echo "FAIL: setup-mac-runner.sh does not parse"
    exit 1
fi

# The stubs fail loudly if a case ever gets past the argument checks.
TMP="$(mktemp -d "${TMPDIR:-/tmp}/ci-runner-setup-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin"
for tool in sudo gh uname id; do
    printf '#!/bin/sh\necho "reached %s" >&2\nexit 97\n' "$tool" > "$TMP/bin/$tool"
    chmod +x "$TMP/bin/$tool"
done

# refused <label> <want message> <args...>
refused() {
    local label=$1 want=$2 out rc=0
    shift 2
    out=$(PATH="$TMP/bin:$PATH" bash "$SETUP" "$@" 2>&1) || rc=$?
    if [ "$rc" -ne 1 ]; then
        note_fail "$label: exit $rc, want 1 ($out)"
    elif [[ "$out" == *reached* ]]; then
        note_fail "$label: got past the argument checks ($out)"
    elif [[ "$out" != *"$want"* ]]; then
        note_fail "$label: '$out' lacks '$want'"
    else
        echo "ok: $label — $out"
    fi
}

help=$(PATH="$TMP/bin:$PATH" bash "$SETUP" --help 2>&1) || note_fail "--help exited non-zero"
for want in "--org ORG" "--runnergroup" "--repo"; do
    [[ "$help" == *"$want"* ]] || note_fail "--help lacks '$want'"
done
[[ "$help" != *reached* ]] || note_fail "--help got past the argument checks"
echo "ok: --help"

refused "--org without a value" "--org needs a value" --org
refused "--runnergroup without a value" "--runnergroup needs a value" --org acme --runnergroup
refused "--repo without a value" "--repo needs a value" --repo
refused "--runnergroup without --org" "--runnergroup needs --org" --runnergroup ci
refused "--repo without a slash" "--repo must be OWNER/NAME" --repo acme
refused "--repo with two slashes" "--repo must be OWNER/NAME" --repo acme/repo/x
refused "--repo with an empty name" "--repo must be OWNER/NAME" --repo acme/
refused "--org with a slash" "--org must be an organization name" --org acme/repo
refused "an unknown argument" "unknown argument: --orgs" --orgs acme

if [ "$FAILURES" -gt 0 ]; then
    echo "$FAILURES failure(s)"
    exit 1
fi
echo "all setup-mac-runner argument tests passed"
