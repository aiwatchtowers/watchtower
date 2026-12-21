#!/bin/bash
set -euo pipefail

# pwd -P: the live-process guard compares against the resolved paths ps prints.
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd -P)"
PROJECT_ROOT="$(dirname "$SCRIPT_DIR")"

# BEGIN profile-selection (extracted verbatim by scripts/tests/test-build-app-profile.sh)
# Source the build profile if present (OAuth credentials, BUILD_FLAVOR etc.).
# ENV_FILE selects an alternative profile (e.g. ENV_FILE=.env.dev make app);
# relative paths resolve against the project root. An explicitly requested
# profile that is missing is a hard error — silently building with default
# credentials would produce an artifact indistinguishable from the right one.
# The default/explicit split keys off the RESOLVED path, so an explicit
# ENV_FILE=.env behaves exactly like not setting ENV_FILE at all (intended).
# A non-default profile must set BUILD_FLAVOR: a flavorless profile build
# would wear the default artifact name while carrying non-default credentials
# — the same mislabeled-artifact failure, from the other direction.
# Flavors deliberately share the bundle id, install path, and Application
# Support directory — same product, different baked credentials. Co-installing
# two flavors on one machine is out of scope.
ENV_FILE="${ENV_FILE:-.env}"
case "$ENV_FILE" in
    /*) : ;;
    *) ENV_FILE="$PROJECT_ROOT/$ENV_FILE" ;;
esac
if [ -f "$ENV_FILE" ]; then
    set -a
    . "$ENV_FILE"
    set +a
elif [ "$ENV_FILE" != "$PROJECT_ROOT/.env" ]; then
    echo "ERROR: build profile '$ENV_FILE' not found" >&2
    exit 1
fi
FLAVOR="${BUILD_FLAVOR:-}"
if [ "$ENV_FILE" != "$PROJECT_ROOT/.env" ] && [ -z "$FLAVOR" ]; then
    echo "ERROR: build profile '$ENV_FILE' must set BUILD_FLAVOR — without it the artifact would be indistinguishable from the default build" >&2
    exit 1
fi
if [ -n "$FLAVOR" ] && ! printf '%s' "$FLAVOR" | grep -Eq '^[A-Za-z0-9._-]+$'; then
    echo "ERROR: BUILD_FLAVOR '$FLAVOR' must match [A-Za-z0-9._-]+ — it lands in ldflags and artifact file names" >&2
    exit 1
fi
FLAVOR_SUFFIX="${FLAVOR:+-$FLAVOR}"
# END profile-selection
# BEGIN corp-flavor-check (extracted verbatim by scripts/tests/test-build-app-profile.sh)
# The corp build is retired (#1988; 0.29.0 is the bridge release and 0.29.1
# the last corp build published): a flavor other than empty (the public build)
# or dev is refused for every build, --dev included. The Makefile refuses it
# the same way for every target.
if [ -n "$FLAVOR" ] && [ "$FLAVOR" != "dev" ]; then
    echo "ERROR: BUILD_FLAVOR '$FLAVOR': the corp build is retired (#1988) — only the public build (no BUILD_FLAVOR) or dev builds" >&2
    exit 1
fi
# END corp-flavor-check
DESKTOP_DIR="$PROJECT_ROOT/WatchtowerDesktop"
# Everything is built into STAGE_DIR, a sibling of build/, and promoted to
# BUILD_DIR by scripts/app-swap.sh only at the very end — so the owner can keep
# running the app from build/Watchtower.app through the whole build. Nothing in
# this script writes to BUILD_DIR directly (pinned by test-app-swap.sh).
BUILD_DIR="$PROJECT_ROOT/build"
STAGE_DIR="$PROJECT_ROOT/build.next"
APP_NAME="Watchtower"
APP_BUNDLE="$STAGE_DIR/$APP_NAME.app"
ENTITLEMENTS="$SCRIPT_DIR/Watchtower.entitlements"
# Mobile hub (iCloud/CloudKit + push): restricted entitlements, used only on
# the real-identity branch with an embedded provisioning profile (app-codesign).
ENTITLEMENTS_CLOUD="$SCRIPT_DIR/Watchtower-cloud.entitlements"
# The CLI helper bundle (cli-helper): only the app's keychain access group, a
# placeholder that provision-profile-check fills from the profile.
CLI_ENTITLEMENTS="$SCRIPT_DIR/WatchtowerCLI.entitlements"
# CFBundleIdentifier of the app (Info.plist below). Every flavor shares it, so
# one provisioning profile serves them all.
BUNDLE_ID="com.watchtower.desktop"

# BEGIN provision-profile-check (extracted verbatim by scripts/tests/test-build-app-cloud.sh)
# WATCHTOWER_PROVISION_PROFILE (optional; usually set in the build profile)
# names a Developer ID provisioning profile for App ID $BUNDLE_ID that grants
# the mobile hub's iCloud container. It is checked here, before the long Swift
# build, so a wrong profile fails fast. A hand-signed app with restricted
# entitlements must also carry com.apple.application-identifier and
# com.apple.developer.team-identifier matching the profile (Xcode adds them;
# codesign does not), so they are copied out of the profile into a temporary
# copy of the cloud entitlements — the team id is never written in the repo.
# The database key lives in the app's default keychain access group, <app id>
# (docs/features/db-encryption.md): the profile's keychain-access-groups must
# cover it, and both the app's copy and the CLI helper's copy
# (SIGNED_CLI_ENTITLEMENTS: application identifier, team identifier and
# keychain-access-groups = [<app id>]) carry it.
# Sets PROVISION_PROFILE, SIGNED_CLOUD_ENTITLEMENTS and SIGNED_CLI_ENTITLEMENTS
# (all empty without a profile); app-codesign embeds and uses them on the
# real-identity branch.
#
# WATCHTOWER_CLOUDKIT_ENV (Production by default, or Development) picks the
# CloudKit environment the hub talks to. A Developer ID build is Production;
# a Mac paired with a phone run from Xcode (a Development build) must be
# signed with an Apple Development identity and a macOS development profile
# and set Development, because the two environments never see each other's
# records (docs/features/mobile-companion.md, "CloudKit environments"). The
# choice rewrites icloud-container-environment and aps-environment in the
# temporary entitlements copy, and the profile must grant it.
HUB_CONTAINER="iCloud.com.aiwatchtowers.watchtower"
PROVISION_PROFILE=""
SIGNED_CLOUD_ENTITLEMENTS=""
SIGNED_CLI_ENTITLEMENTS=""
CLOUDKIT_ENV="${WATCHTOWER_CLOUDKIT_ENV:-Production}"
case "$CLOUDKIT_ENV" in
    Production) APS_ENV="production" ;;
    Development) APS_ENV="development" ;;
    *)
        echo "ERROR: WATCHTOWER_CLOUDKIT_ENV '$CLOUDKIT_ENV' is neither Production nor Development" >&2
        exit 1
        ;;
esac
if [ -n "${WATCHTOWER_PROVISION_PROFILE:-}" ]; then
    case "$WATCHTOWER_PROVISION_PROFILE" in
        /*) PROVISION_PROFILE="$WATCHTOWER_PROVISION_PROFILE" ;;
        *) PROVISION_PROFILE="$PROJECT_ROOT/$WATCHTOWER_PROVISION_PROFILE" ;;
    esac
    if [ ! -f "$PROVISION_PROFILE" ]; then
        echo "ERROR: WATCHTOWER_PROVISION_PROFILE '$PROVISION_PROFILE' not found — refusing to build without the mobile hub it asked for" >&2
        exit 1
    fi
    PROFILE_WORK_DIR=$(mktemp -d)
    trap 'rm -rf "$PROFILE_WORK_DIR"' EXIT
    PROFILE_PLIST="$PROFILE_WORK_DIR/profile.plist"
    if ! security cms -D -i "$PROVISION_PROFILE" > "$PROFILE_PLIST" 2> "$PROFILE_WORK_DIR/cms.err"; then
        echo "ERROR: WATCHTOWER_PROVISION_PROFILE '$PROVISION_PROFILE' could not be decoded (security cms -D): $(cat "$PROFILE_WORK_DIR/cms.err")" >&2
        exit 1
    fi
    PROFILE_APP_ID=$(/usr/libexec/PlistBuddy -c 'Print :Entitlements:com.apple.application-identifier' "$PROFILE_PLIST" 2>/dev/null || true)
    PROFILE_TEAM_ID=$(/usr/libexec/PlistBuddy -c 'Print :Entitlements:com.apple.developer.team-identifier' "$PROFILE_PLIST" 2>/dev/null || true)
    if [ -z "$PROFILE_TEAM_ID" ] || [ "$PROFILE_APP_ID" != "$PROFILE_TEAM_ID.$BUNDLE_ID" ]; then
        echo "ERROR: WATCHTOWER_PROVISION_PROFILE '$PROVISION_PROFILE' is for App ID '${PROFILE_APP_ID:-<none>}' (team '${PROFILE_TEAM_ID:-<none>}'); the app is <TEAM>.$BUNDLE_ID — make a Developer ID profile for that App ID" >&2
        exit 1
    fi
    if ! /usr/libexec/PlistBuddy -c 'Print :Entitlements:com.apple.developer.icloud-container-identifiers' "$PROFILE_PLIST" 2>/dev/null \
        | sed -E 's/^[[:space:]]+//' | grep -qxF "$HUB_CONTAINER"; then
        echo "ERROR: WATCHTOWER_PROVISION_PROFILE '$PROVISION_PROFILE' does not grant the iCloud container $HUB_CONTAINER" >&2
        exit 1
    fi
    # profile_values <key>: the profile entitlement's value(s), one per line
    # (a string prints as itself, an array as its elements).
    profile_values() {
        /usr/libexec/PlistBuddy -c "Print :Entitlements:$1" "$PROFILE_PLIST" 2>/dev/null \
            | sed -E 's/^[[:space:]]+//' || true
    }
    # icloud-services is an array, or "*" (every service) in an Xcode-made profile.
    if ! profile_values com.apple.developer.icloud-services | grep -qxE 'CloudKit|\*'; then
        echo "ERROR: WATCHTOWER_PROVISION_PROFILE '$PROVISION_PROFILE' does not grant CloudKit (com.apple.developer.icloud-services)" >&2
        exit 1
    fi
    if ! profile_values com.apple.developer.icloud-container-environment | grep -qxF "$CLOUDKIT_ENV"; then
        echo "ERROR: WATCHTOWER_PROVISION_PROFILE '$PROVISION_PROFILE' does not grant the CloudKit environment $CLOUDKIT_ENV (WATCHTOWER_CLOUDKIT_ENV) — a Developer ID profile grants Production only; Development needs a macOS development profile" >&2
        exit 1
    fi
    PROFILE_APS_ENV=$(profile_values com.apple.developer.aps-environment)
    if [ -z "$PROFILE_APS_ENV" ]; then
        echo "ERROR: WATCHTOWER_PROVISION_PROFILE '$PROVISION_PROFILE' has no aps-environment — enable Push Notifications for the App ID and download the profile again" >&2
        exit 1
    fi
    if [ "$PROFILE_APS_ENV" != "$APS_ENV" ]; then
        echo "ERROR: WATCHTOWER_PROVISION_PROFILE '$PROVISION_PROFILE' has aps-environment '$PROFILE_APS_ENV'; WATCHTOWER_CLOUDKIT_ENV=$CLOUDKIT_ENV needs '$APS_ENV'" >&2
        exit 1
    fi
    # keychain-access-groups is an array of patterns: a Developer ID profile
    # grants "<TEAM>.*", an explicit one "<TEAM>.<bundle id>".
    KEYCHAIN_GROUP_COVERED=false
    while IFS= read -r group; do
        # shellcheck disable=SC2254 # the profile's value is a glob on purpose
        case "$PROFILE_APP_ID" in $group) KEYCHAIN_GROUP_COVERED=true ;; esac
    done < <(profile_values keychain-access-groups | grep -vxE 'Array \{|\}')
    if ! $KEYCHAIN_GROUP_COVERED; then
        echo "ERROR: WATCHTOWER_PROVISION_PROFILE '$PROVISION_PROFILE' does not grant the keychain access group <TEAM>.$BUNDLE_ID (keychain-access-groups) — the database key lives there; download a profile for the App ID again" >&2
        exit 1
    fi
    SIGNED_CLOUD_ENTITLEMENTS="$PROFILE_WORK_DIR/Watchtower-cloud.entitlements"
    cp "$ENTITLEMENTS_CLOUD" "$SIGNED_CLOUD_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Add :com.apple.application-identifier string $PROFILE_APP_ID" "$SIGNED_CLOUD_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Add :com.apple.developer.team-identifier string $PROFILE_TEAM_ID" "$SIGNED_CLOUD_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Set :com.apple.developer.icloud-container-environment $CLOUDKIT_ENV" "$SIGNED_CLOUD_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Set :com.apple.developer.aps-environment $APS_ENV" "$SIGNED_CLOUD_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Add :keychain-access-groups array" "$SIGNED_CLOUD_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Add :keychain-access-groups:0 string $PROFILE_APP_ID" "$SIGNED_CLOUD_ENTITLEMENTS"
    SIGNED_CLI_ENTITLEMENTS="$PROFILE_WORK_DIR/WatchtowerCLI.entitlements"
    cp "$CLI_ENTITLEMENTS" "$SIGNED_CLI_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Add :com.apple.application-identifier string $PROFILE_APP_ID" "$SIGNED_CLI_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Add :com.apple.developer.team-identifier string $PROFILE_TEAM_ID" "$SIGNED_CLI_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Delete :keychain-access-groups" "$SIGNED_CLI_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Add :keychain-access-groups array" "$SIGNED_CLI_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Add :keychain-access-groups:0 string $PROFILE_APP_ID" "$SIGNED_CLI_ENTITLEMENTS"
    echo "==> Provisioning profile OK: $PROFILE_APP_ID with $HUB_CONTAINER (CloudKit $CLOUDKIT_ENV)"
fi
# END provision-profile-check

# Parse flags
DEV_MODE=false
VERSION=""
for arg in "$@"; do
    case "$arg" in
        --dev) DEV_MODE=true ;;
        *) VERSION="$arg" ;;
    esac
done
VERSION="${VERSION:-0.2.0}"

# BEGIN relay-origin-check (extracted verbatim by scripts/tests/test-build-app-relay.sh)
# WATCHTOWER_RELAY_ORIGIN_DEFAULT (from the build profile) becomes the CLI's
# build-time default relay origin, watchtower/internal/hub.DefaultRelayOrigin
# (Go hub: the origin the relay session announces), checked here before
# anything is built. A release version — one starting with [v]X.Y.Z, a
# prerelease such as v1.2.3-rc1 included — must pin the relay origin; any
# other version may leave it empty, and so may --dev.
RELAY_ORIGIN_DEFAULT="${WATCHTOWER_RELAY_ORIGIN_DEFAULT:-}"
if ! $DEV_MODE && [ -z "$RELAY_ORIGIN_DEFAULT" ] \
    && printf '%s' "$VERSION" | grep -Eq '^v?[0-9]+\.[0-9]+\.[0-9]+'; then
    echo "ERROR: WATCHTOWER_RELAY_ORIGIN_DEFAULT is empty: a release build must pin the relay origin" >&2
    exit 1
fi
# END relay-origin-check

# BEGIN shared-jira-check (extracted verbatim by scripts/tests/test-build-app-profile.sh)
# Our shared Atlassian app is retired (#1887 D4): a public release (no
# BUILD_FLAVOR, a release version as above, not --dev) must not bake
# WATCHTOWER_JIRA_CLIENT_ID/SECRET — a sign-in goes through a company's own
# Atlassian app. --dev, non-release and dev-flavor builds may keep them
# (development; `ENV_FILE=.env.dev make app` gets a git-describe version).
if ! $DEV_MODE && [ -z "$FLAVOR" ] \
    && { [ -n "${WATCHTOWER_JIRA_CLIENT_ID:-}" ] || [ -n "${WATCHTOWER_JIRA_CLIENT_SECRET:-}" ]; } \
    && printf '%s' "$VERSION" | grep -Eq '^v?[0-9]+\.[0-9]+\.[0-9]+'; then
    echo "ERROR: WATCHTOWER_JIRA_CLIENT_ID/SECRET are set: a public release must not bake the retired shared Atlassian app — remove them from the build profile" >&2
    exit 1
fi
# END shared-jira-check

# NOTARIZE_PROFILE is only read on the release path (dev mode exits before
# notarization), so one unconditional default suffices.
NOTARIZE_PROFILE="${NOTARIZE_PROFILE:-}"

# BEGIN bridge-profile-check (extracted verbatim by scripts/tests/test-build-app-bridge.sh)
# WatchtowerCloudBridge.app (Go hub spec §6.2), the helper that serves the Go hub's CloudKit transport,
# signs with its own Developer ID provisioning profile: App ID com.watchtower.desktop.cloudbridge with
# iCloud (the app's container) and Push Notifications, named by WATCHTOWER_BRIDGE_PROFILE in the build
# profile (.env, gitignored). A release build (not --dev, NOTARIZE_PROFILE set: the notarized path) needs
# it and stops here, before anything is built, without it; any other build leaves the helper out with a
# warning (no CloudKit bridge in that build). A profile that is set is always checked
# (scripts/check-bridge-signing.sh --profile). Sets BRIDGE_PROFILE (empty = no helper) and
# SIGNED_BRIDGE_ENTITLEMENTS: a temporary copy of the helper's entitlements with the application and team
# identifiers from the profile and the WATCHTOWER_CLOUDKIT_ENV environment.
BRIDGE_ENTITLEMENTS="$PROJECT_ROOT/WatchtowerDesktop/Resources/WatchtowerCloudBridge/WatchtowerCloudBridge.entitlements"
BRIDGE_PROFILE=""
SIGNED_BRIDGE_ENTITLEMENTS=""
if [ -z "${WATCHTOWER_BRIDGE_PROFILE:-}" ]; then
    if ! $DEV_MODE && [ -n "$NOTARIZE_PROFILE" ]; then
        echo "ERROR: WATCHTOWER_BRIDGE_PROFILE is not set — create the App ID com.watchtower.desktop.cloudbridge with iCloud ($HUB_CONTAINER) and Push Notifications and a Developer ID provisioning profile for it, then put its path in .env as WATCHTOWER_BRIDGE_PROFILE" >&2
        exit 1
    fi
    echo "WARNING: WATCHTOWER_BRIDGE_PROFILE is not set — building without the CloudKit bridge (WatchtowerCloudBridge.app); a release build needs it." >&2
else
    case "$WATCHTOWER_BRIDGE_PROFILE" in
        /*) BRIDGE_PROFILE="$WATCHTOWER_BRIDGE_PROFILE" ;;
        *) BRIDGE_PROFILE="$PROJECT_ROOT/$WATCHTOWER_BRIDGE_PROFILE" ;;
    esac
    HUB_CONTAINER="$HUB_CONTAINER" CLOUDKIT_ENV="$CLOUDKIT_ENV" "$SCRIPT_DIR/check-bridge-signing.sh" --profile "$BRIDGE_PROFILE" || exit 1
    BRIDGE_WORK_DIR=$(mktemp -d)
    trap 'rm -rf "${PROFILE_WORK_DIR:-}" "$BRIDGE_WORK_DIR"' EXIT
    security cms -D -i "$BRIDGE_PROFILE" > "$BRIDGE_WORK_DIR/profile.plist"
    BRIDGE_APP_ID=$(/usr/libexec/PlistBuddy -c 'Print :Entitlements:com.apple.application-identifier' "$BRIDGE_WORK_DIR/profile.plist")
    BRIDGE_TEAM_ID=$(/usr/libexec/PlistBuddy -c 'Print :Entitlements:com.apple.developer.team-identifier' "$BRIDGE_WORK_DIR/profile.plist" 2>/dev/null || true)
    if [ -z "$BRIDGE_TEAM_ID" ] || [ "$BRIDGE_APP_ID" != "$BRIDGE_TEAM_ID.com.watchtower.desktop.cloudbridge" ]; then
        echo "ERROR: WATCHTOWER_BRIDGE_PROFILE '$BRIDGE_PROFILE' is for App ID '$BRIDGE_APP_ID' (team '${BRIDGE_TEAM_ID:-<none>}'); the helper is <TEAM>.com.watchtower.desktop.cloudbridge" >&2
        exit 1
    fi
    SIGNED_BRIDGE_ENTITLEMENTS="$BRIDGE_WORK_DIR/WatchtowerCloudBridge.entitlements"
    cp "$BRIDGE_ENTITLEMENTS" "$SIGNED_BRIDGE_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Add :com.apple.application-identifier string $BRIDGE_APP_ID" "$SIGNED_BRIDGE_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Add :com.apple.developer.team-identifier string $BRIDGE_TEAM_ID" "$SIGNED_BRIDGE_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Set :com.apple.developer.icloud-container-environment $CLOUDKIT_ENV" "$SIGNED_BRIDGE_ENTITLEMENTS"
    /usr/libexec/PlistBuddy -c "Set :com.apple.developer.aps-environment $APS_ENV" "$SIGNED_BRIDGE_ENTITLEMENTS"
    echo "==> Bridge provisioning profile OK: $BRIDGE_APP_ID (CloudKit $CLOUDKIT_ENV)"
fi
# END bridge-profile-check

# BEGIN retired-slack-id-check (extracted verbatim by scripts/tests/test-build-app-retired-slack-id.sh)
# The shared Slack app the public builds used to ship is retired (#1709). A release (not --dev,
# NOTARIZE_PROFILE set: the notarized path; every release is the public build since the corp build
# retired, #1988) must bake its client id into auth.RetiredSharedClientID so the app recognises accounts
# still authorised through it. Stops before anything is built.
# Since Task 18 no build bakes a Slack app (A15): a release refuses a Slack client secret and any
# WATCHTOWER_OAUTH_CLIENT_ID (review ruling).
RETIRED_SLACK_CLIENT_ID="${RETIRED_SLACK_CLIENT_ID:-}"
SLACK_RELEASE=false
if ! $DEV_MODE && [ -n "$NOTARIZE_PROFILE" ]; then
    SLACK_RELEASE=true
fi
if $SLACK_RELEASE && [ -z "$RETIRED_SLACK_CLIENT_ID" ]; then
    echo "ERROR: a public release must set RETIRED_SLACK_CLIENT_ID (recognises accounts on the retired shared Slack app)" >&2
    exit 1
fi
if $SLACK_RELEASE && [ -n "${WATCHTOWER_OAUTH_CLIENT_SECRET:-}" ]; then
    echo "ERROR: a release must not set WATCHTOWER_OAUTH_CLIENT_SECRET (no build bakes a Slack app any more; drop it from the build profile)" >&2
    exit 1
fi
if $SLACK_RELEASE && [ -n "${WATCHTOWER_OAUTH_CLIENT_ID:-}" ]; then
    echo "ERROR: a public release must not set WATCHTOWER_OAUTH_CLIENT_ID (no public build bakes a Slack app; a baked id would become the backfill source for old shared-app rows; drop it from the build profile)" >&2
    exit 1
fi
# The value lands unquoted inside -ldflags, so any build rejects a value with whitespace in it.
case "$RETIRED_SLACK_CLIENT_ID" in
    *[[:space:]]*)
        echo "ERROR: RETIRED_SLACK_CLIENT_ID must be a single token without whitespace (it is passed to -ldflags unquoted)" >&2
        exit 1
        ;;
esac
# END retired-slack-id-check

# Without create-dmg the DMG silently degrades to a bare hdiutil image (no
# window layout, opens like a plain folder), so surface that up front.
if ! $DEV_MODE && ! command -v create-dmg &>/dev/null; then
    echo "WARNING: create-dmg not found — DMG will be a bare hdiutil image without installer window layout." >&2
    echo "         Install it with: brew install create-dmg" >&2
fi
FLAVOR_NOTE="${FLAVOR:+ [flavor: $FLAVOR]}"
if $DEV_MODE; then
    echo "==> Building Watchtower v$VERSION (arm64)$FLAVOR_NOTE [DEV MODE — no DMG/ZIP/notarization]"
else
    echo "==> Building Watchtower v$VERSION (arm64)$FLAVOR_NOTE"
fi
echo ""

# shellcheck source=lib/app-guard.sh
. "$SCRIPT_DIR/lib/app-guard.sh"

# BEGIN finish-staged-build (extracted verbatim by scripts/tests/test-app-swap.sh)
# finish_staged_build — marks the staging dir complete and hands it to
# app-swap.sh. While anything runs from build/ the swap is DEFERRED (exit 3):
# the result stays in STAGE_DIR and the build ends with a banner telling the
# owner to quit the app and run `make app-swap`. A dev build then exits 0; a
# release build exits 3 too (finish_exit), so a release flow that picks up
# build/*.dmg / *.zip after `make app` can never ship the previous build's
# artifacts. Any other swap failure fails the build. Sets OUT_DIR (where
# the artifacts ended up), APP_BUNDLE and SWAP_DEFERRED.
# app-swap.sh runs as a child process, not a sourced function, so its own
# set -e stays in force despite the `||` here. WAIT is cleared for it: an
# exported WAIT=1 must not turn the end of a build into a 10-minute wait.
finish_staged_build() {
    touch "$STAGE_DIR/$STAGED_BUILD_MARKER"
    cd "$PROJECT_ROOT"
    local swap_rc=0
    WAIT='' "$SCRIPT_DIR/app-swap.sh" || swap_rc=$?
    case "$swap_rc" in
        0) OUT_DIR="$BUILD_DIR"; SWAP_DEFERRED=false ;;
        3) OUT_DIR="$STAGE_DIR"; SWAP_DEFERRED=true ;;
        *)
            echo "ERROR: the build finished but promoting it to $BUILD_DIR failed (app-swap exit $swap_rc); the finished build is in $STAGE_DIR" >&2
            exit "$swap_rc"
            ;;
    esac
    APP_BUNDLE="$OUT_DIR/$APP_NAME.app"
}

# finish_exit — the build's last step: prints the deferral banner when the
# swap was deferred and exits (3 for a deferred release build, else 0).
finish_exit() {
    if $SWAP_DEFERRED; then
        echo ""
        echo "!!! BUILD OK, NOT YET IN build/: Watchtower is running from $BUILD_DIR."
        if ! $DEV_MODE; then
            echo "!!! Release artifacts (DMG/ZIP/checksums) are in $STAGE_DIR — they become build/ after 'make app-swap'."
        fi
        echo "!!! Quit Watchtower (⌘Q), then run: make app-swap   (or: WAIT=1 make app-swap)"
        if ! $DEV_MODE; then
            exit 3
        fi
    fi
    exit 0
}
# END finish-staged-build

# Clean the previous staging dir only; build/ stays untouched until the swap.
# Someone may have launched a deferred staged build straight from build.next/:
# the same live-process rule applies to the directory we are about to delete.
RUNNING_FROM_STAGE=$(running_from "$STAGE_DIR") || {
    echo "ERROR: could not read the process list (ps failed) — refusing to delete $STAGE_DIR" >&2
    exit 1
}
if [ -n "$RUNNING_FROM_STAGE" ]; then
    echo "ERROR: a Watchtower process is running from $STAGE_DIR — quit it before rebuilding:" >&2
    printf '%s\n' "$RUNNING_FROM_STAGE" >&2
    exit 1
fi
rm -rf "$STAGE_DIR"
mkdir -p "$STAGE_DIR"

# 1. Build Go CLI
echo "==> Building Go CLI..."
cd "$PROJECT_ROOT"
COMMIT=$(git rev-parse --short HEAD 2>/dev/null || echo "unknown")
BUILD_DATE=$(date -u +"%Y-%m-%dT%H:%M:%SZ")
OAUTH_ID="${WATCHTOWER_OAUTH_CLIENT_ID:-}"
OAUTH_SECRET="${WATCHTOWER_OAUTH_CLIENT_SECRET:-}"
GOOGLE_ID="${WATCHTOWER_GOOGLE_CLIENT_ID:-}"
GOOGLE_SECRET="${WATCHTOWER_GOOGLE_CLIENT_SECRET:-}"
JIRA_ID="${WATCHTOWER_JIRA_CLIENT_ID:-}"
LINEAR_ID="${WATCHTOWER_LINEAR_CLIENT_ID:-}"
JIRA_SECRET="${WATCHTOWER_JIRA_CLIENT_SECRET:-}"
MS_ID="${WATCHTOWER_MICROSOFT_CLIENT_ID:-}"
# -tags codegrammars: the code index's full grammar set (an untagged build
# carries only Go, Swift and Python).
# identity.KeychainBuildFlag=false: the Go hub keeps its identity in the file
# store on a desktop host — the real-Mac Keychain check (scripts/hub-keychain-check.sh,
# docs/features/go-hub.md "Keychain check") failed: a newer build cannot
# delete the items an older build created.
GOARCH=arm64 CGO_ENABLED=1 go build -trimpath -tags codegrammars \
    -ldflags="-s -w -X watchtower/cmd.Version=${VERSION} -X watchtower/cmd.Commit=${COMMIT} -X watchtower/cmd.BuildDate=${BUILD_DATE} -X watchtower/cmd.BuildFlavor=${FLAVOR} -X watchtower/internal/auth.DefaultClientID=${OAUTH_ID} -X watchtower/internal/auth.DefaultClientSecret=${OAUTH_SECRET} -X watchtower/internal/auth.RetiredSharedClientID=${RETIRED_SLACK_CLIENT_ID} -X watchtower/internal/calendar.DefaultGoogleClientID=${GOOGLE_ID} -X watchtower/internal/calendar.DefaultGoogleClientSecret=${GOOGLE_SECRET} -X watchtower/internal/jira.DefaultJiraClientID=${JIRA_ID} -X watchtower/internal/jira.DefaultJiraClientSecret=${JIRA_SECRET} -X watchtower/internal/linear.DefaultLinearClientID=${LINEAR_ID} -X watchtower/internal/imap.DefaultMicrosoftClientID=${MS_ID} -X watchtower/internal/hub.DefaultRelayOrigin=${RELAY_ORIGIN_DEFAULT} -X watchtower/internal/hub/identity.KeychainBuildFlag=false" \
    -o "$STAGE_DIR/watchtower" .
echo "    Go CLI built ($(du -h "$STAGE_DIR/watchtower" | cut -f1))"

# 2. Build Swift desktop app
# POC (code viewer): the Monaco build is fetched, not committed.
"$SCRIPT_DIR/fetch-monaco.sh"
echo "==> Building Desktop app..."
cd "$DESKTOP_DIR"
swift build -c release --arch arm64 2>&1

BINARY=$(swift build -c release --arch arm64 --show-bin-path)/WatchtowerDesktop

if [ ! -f "$BINARY" ]; then
    echo "ERROR: Desktop binary not found at $BINARY"
    exit 1
fi

# The watchtower-ocr helper (Vision OCR for attachment scans, run by the Go
# CLI): its own small executable target with no GRDB/ML dependencies.
swift build -c release --arch arm64 --product watchtower-ocr 2>&1
OCR_HELPER=$(swift build -c release --arch arm64 --show-bin-path)/watchtower-ocr
if [ ! -f "$OCR_HELPER" ]; then
    echo "ERROR: OCR helper not found at $OCR_HELPER"
    exit 1
fi

# The CloudKit bridge helper (Go hub spec §6.2): CloudBridgeCore + main.swift, no ML stack. Built only
# when bridge-profile-check found its profile.
BRIDGE_BINARY=""
if [ -n "$BRIDGE_PROFILE" ]; then
    swift build -c release --arch arm64 --product WatchtowerCloudBridge 2>&1
    BRIDGE_BINARY=$(swift build -c release --arch arm64 --show-bin-path)/WatchtowerCloudBridge
    if [ ! -f "$BRIDGE_BINARY" ]; then
        echo "ERROR: CloudKit bridge not found at $BRIDGE_BINARY"
        exit 1
    fi
fi

echo "==> Creating app bundle..."

# Create .app structure
mkdir -p "$APP_BUNDLE/Contents/MacOS"
mkdir -p "$APP_BUNDLE/Contents/Resources"

# Copy desktop binary
cp "$BINARY" "$APP_BUNDLE/Contents/MacOS/WatchtowerDesktop"

# BEGIN embed-frameworks (extracted verbatim by scripts/tests/test-build-app-frameworks.sh)
# Dynamic frameworks SwiftPM links the app against — SQLCipher.framework, the
# SQLite engine under our GRDB fork (#603) — sit next to the binary in the bin
# path, found there through the linker's @loader_path rpath. In the bundle
# they go to Contents/Frameworks/, so the binary also needs the standard
# @executable_path/../Frameworks rpath (a dependency cannot add linker flags,
# hence install_name_tool here). Every @rpath/<name>.framework the binary
# loads must be embedded, or the app dies at launch in dyld. app-codesign
# signs them before the bundle.
FRAMEWORKS_SRC_DIR=$(swift build -c release --arch arm64 --show-bin-path)
FRAMEWORKS_DIR="$APP_BUNDLE/Contents/Frameworks"
APP_EXECUTABLE="$APP_BUNDLE/Contents/MacOS/WatchtowerDesktop"
mkdir -p "$FRAMEWORKS_DIR"
for fw in "$FRAMEWORKS_SRC_DIR"/*.framework; do
    [ -d "$fw" ] || continue
    ditto "$fw" "$FRAMEWORKS_DIR/$(basename "$fw")"
    echo "    Embedded framework: $(basename "$fw")"
done
for fw_name in $(otool -L "$APP_EXECUTABLE" | sed -n 's|^[[:space:]]*@rpath/\([^/]*\.framework\)/.*|\1|p'); do
    if [ ! -d "$FRAMEWORKS_DIR/$fw_name" ]; then
        echo "ERROR: WatchtowerDesktop loads @rpath/$fw_name, but it is not in $FRAMEWORKS_SRC_DIR"
        exit 1
    fi
done
if ! grep -qF 'path @executable_path/../Frameworks ' <<<"$(otool -l "$APP_EXECUTABLE")"; then
    install_name_tool -add_rpath "@executable_path/../Frameworks" "$APP_EXECUTABLE"
fi
# END embed-frameworks

# Copy SPM resource bundles into Contents/Resources/ (standard macOS .app location)
# AppBundle.resources searches here via Bundle.main.resourceURL
RESOURCE_BUNDLE_DIR=$(swift build -c release --arch arm64 --show-bin-path)
for bundle in "$RESOURCE_BUNDLE_DIR"/*.bundle; do
    if [ -d "$bundle" ]; then
        cp -R "$bundle" "$APP_BUNDLE/Contents/Resources/"
        echo "    Copied resource bundle: $(basename "$bundle")"
    fi
done

# Build MLX's Metal kernel library and ship it as the SwiftPM resource bundle
# MLX searches at runtime (Contents/Resources/mlx-swift_Cmlx.bundle/default.metallib
# — what an Xcode build would have produced). SwiftPM CLI builds cannot compile
# Metal shaders (mlx-swift README), so without this any MLX inference (Qwen3
# engine) aborts the app with "Failed to load the default metallib". A bare
# metallib in Contents/MacOS is NOT an option: codesign --strict treats it as an
# unsigned subcomponent and verification fails.
echo "==> Building MLX metallib..."
# speech-swift's script passes no deployment target, so the Metal compiler builds
# for the SDK's own macOS (v0.28.1's metallib says macosx26.4); Xcode 27.2's Metal
# Toolchain (32023.922) then rejects MLX's steel kernels. MLX's own CMake passes
# -mmacosx-version-min. macOS 15 (Metal 3.2) is the lowest that compiles every
# kernel: fence.metal needs Metal 3.2, so the app's macOS 14 floor does not. We run
# a copy of the script with the flag added, and stop if its line has moved.
METALLIB_SCRIPT="$(mktemp "${TMPDIR:-/tmp}/build_mlx_metallib.XXXXXX")"
sed 's/^\([[:space:]]*\)-fno-fast-math$/\1-fno-fast-math\
\1-mmacosx-version-min=15.0/' "$DESKTOP_DIR/.build/checkouts/speech-swift/scripts/build_mlx_metallib.sh" > "$METALLIB_SCRIPT"
if ! grep -q -- '^[[:space:]]*-mmacosx-version-min=15.0$' "$METALLIB_SCRIPT"; then
    echo "error: speech-swift's build_mlx_metallib.sh changed; could not add the Metal deployment target" >&2
    rm -f "$METALLIB_SCRIPT"
    exit 1
fi
# BUILD_DIR here is scoped to the child script only (speech-swift's script reads it); the outer $BUILD_DIR is untouched.
METALLIB_RC=0
BUILD_DIR="$DESKTOP_DIR/.build" bash "$METALLIB_SCRIPT" release || METALLIB_RC=$?
rm -f "$METALLIB_SCRIPT"
[ "$METALLIB_RC" -eq 0 ] || exit "$METALLIB_RC"
MLX_BUNDLE="$APP_BUNDLE/Contents/Resources/mlx-swift_Cmlx.bundle"
mkdir -p "$MLX_BUNDLE"
cp "$DESKTOP_DIR/.build/release/mlx.metallib" "$MLX_BUNDLE/default.metallib"
cat > "$MLX_BUNDLE/Info.plist" << 'MLXPLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleDevelopmentRegion</key>
    <string>en</string>
</dict>
</plist>
MLXPLIST
echo "    Bundled default.metallib ($(du -h "$MLX_BUNDLE/default.metallib" | cut -f1))"

# BEGIN cli-helper (extracted verbatim by scripts/tests/test-build-app-cli-helper.sh)
# The Go CLI ships as a helper bundle, Contents/Helpers/Watchtower CLI.app: a
# bare Mach-O cannot embed the provisioning profile that authorizes the
# keychain access group holding the database key (spec §5.3 of
# docs/superpowers/specs/2026-10-21-db-encryption-design.md). Its Info.plist
# comes from WatchtowerCLI-Info.plist.in with this build's version;
# app-codesign embeds the app's profile and signs it. Contents/MacOS/watchtower
# stays as a relative symlink into the helper, so existing links to it
# (install.sh, Homebrew) keep working. CLIBinaryStore copies the bundle.
CLI_HELPER_APP="$APP_BUNDLE/Contents/Helpers/Watchtower CLI.app"
mkdir -p "$CLI_HELPER_APP/Contents/MacOS"
cp "$STAGE_DIR/watchtower" "$CLI_HELPER_APP/Contents/MacOS/watchtower"
CLI_HELPER_PLIST=$(cat "$SCRIPT_DIR/WatchtowerCLI-Info.plist.in")
printf '%s\n' "${CLI_HELPER_PLIST//@VERSION@/${VERSION#v}}" > "$CLI_HELPER_APP/Contents/Info.plist"
ln -s "../Helpers/Watchtower CLI.app/Contents/MacOS/watchtower" "$APP_BUNDLE/Contents/MacOS/watchtower"
# END cli-helper

# The OCR helper stays in Contents/MacOS (the CLI looks for watchtower-ocr
# beside the path it was started as, the store's bin/watchtower included;
# CLIBinaryStore copies it next to its symlink).
cp "$OCR_HELPER" "$APP_BUNDLE/Contents/MacOS/watchtower-ocr"

# BEGIN bridge-bundle (extracted verbatim by scripts/tests/test-build-app-bridge.sh)
# WatchtowerCloudBridge.app at Contents/Helpers/: the executable, its Info.plist (bundle id
# com.watchtower.desktop.cloudbridge, LSUIElement) with this build's version, and its provisioning profile
# as Contents/embedded.provisionprofile. It loads the app's embedded frameworks (SQLCipher under GRDB)
# from Watchtower.app/Contents/Frameworks, four levels up from its MacOS dir. app-codesign signs it
# (sign_bridge) before the outer bundle. Without a bridge profile (bridge-profile-check) there is no helper:
# BRIDGE_APP stays empty and nothing below touches it.
BRIDGE_APP=""
BRIDGE_EXECUTABLE=""
if [ -n "$BRIDGE_PROFILE" ]; then
    BRIDGE_APP="$APP_BUNDLE/Contents/Helpers/WatchtowerCloudBridge.app"
    BRIDGE_EXECUTABLE="$BRIDGE_APP/Contents/MacOS/WatchtowerCloudBridge"
    mkdir -p "$BRIDGE_APP/Contents/MacOS"
    cp "$BRIDGE_BINARY" "$BRIDGE_EXECUTABLE"
    cp "$PROJECT_ROOT/WatchtowerDesktop/Resources/WatchtowerCloudBridge/Info.plist" "$BRIDGE_APP/Contents/Info.plist"
    /usr/libexec/PlistBuddy -c "Set :CFBundleShortVersionString ${VERSION#v}" "$BRIDGE_APP/Contents/Info.plist"
    /usr/libexec/PlistBuddy -c "Set :CFBundleVersion ${VERSION#v}" "$BRIDGE_APP/Contents/Info.plist"
    cp "$BRIDGE_PROFILE" "$BRIDGE_APP/Contents/embedded.provisionprofile"
    if ! grep -qF 'path @executable_path/../../../../Frameworks ' <<<"$(otool -l "$BRIDGE_EXECUTABLE")"; then
        install_name_tool -add_rpath "@executable_path/../../../../Frameworks" "$BRIDGE_EXECUTABLE"
    fi
    echo "    Embedded helper: Contents/Helpers/WatchtowerCloudBridge.app"
else
    echo "    WARNING: no CloudKit bridge in this build (WATCHTOWER_BRIDGE_PROFILE not set)."
fi
# END bridge-bundle

# BEGIN sdk-stamp (extracted verbatim by scripts/tests/test-build-app-sdk-stamp.sh)
# Since Xcode 27, SwiftPM's release build links against the current SDK but
# records sdk = minos (14.0) in LC_BUILD_VERSION. AppKit picks its design
# generation from that linked-SDK version, so such a binary runs in the
# macOS 14 compatibility look (no Liquid Glass) while the CI release (Xcode
# 26.x records the real SDK) gets the new one. Re-stamp the bundled copies
# with the real SDK version (a no-op when it is already right) before they are
# signed; SwiftPM's own output in .build stays untouched so its cache holds.
build_version_field() {
    vtool -show-build "$1" | awk -v f="$2" '$1 == f { print $2; exit }'
}

stamp_sdk_version() {
    local bin="$1" sdk="$2" minos recorded
    minos=$(build_version_field "$bin" minos)
    if [ -z "$minos" ]; then
        echo "ERROR: no LC_BUILD_VERSION minos in $bin"
        return 1
    fi
    if ! vtool -set-build-version macos "$minos" "$sdk" -replace -output "$bin.sdkstamp" "$bin"; then
        echo "ERROR: vtool could not stamp sdk $sdk into $bin"
        rm -f "$bin.sdkstamp"
        return 1
    fi
    mv "$bin.sdkstamp" "$bin"
    recorded=$(build_version_field "$bin" sdk)
    if [ "$recorded" != "$sdk" ] || [ "$recorded" = "$minos" ]; then
        echo "ERROR: $bin records sdk '$recorded' (minos $minos, SDK $sdk); AppKit would run it in the macOS $minos compatibility look"
        return 1
    fi
    echo "    Stamped $(basename "$bin"): minos $minos, sdk $recorded"
}
# END sdk-stamp

MACOS_SDK_VERSION=$(xcrun --sdk macosx --show-sdk-version)
# vtool prints a bare major version as "N.0"; match it so the check compares like with like.
case "$MACOS_SDK_VERSION" in *.*) ;; *) MACOS_SDK_VERSION="$MACOS_SDK_VERSION.0" ;; esac
stamp_sdk_version "$APP_BUNDLE/Contents/MacOS/WatchtowerDesktop" "$MACOS_SDK_VERSION" || exit 1
stamp_sdk_version "$APP_BUNDLE/Contents/MacOS/watchtower-ocr" "$MACOS_SDK_VERSION" || exit 1
if [ -n "$BRIDGE_EXECUTABLE" ]; then stamp_sdk_version "$BRIDGE_EXECUTABLE" "$MACOS_SDK_VERSION" || exit 1; fi

# The licence notices of the third-party code compiled into the CLI (the
# tree-sitter runtime and the code index's grammars): MIT, Apache-2.0 and
# MPL-2.0 need them to reach whoever receives the binary. Guarded by
# scripts/tests/test-build-app-notices.sh.
cp "$PROJECT_ROOT/THIRD_PARTY_NOTICES.md" "$APP_BUNDLE/Contents/Resources/THIRD_PARTY_NOTICES.md"

# Create Info.plist
cat > "$APP_BUNDLE/Contents/Info.plist" << PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleExecutable</key>
    <string>WatchtowerDesktop</string>
    <key>CFBundleIdentifier</key>
    <string>$BUNDLE_ID</string>
    <key>CFBundleName</key>
    <string>Watchtower</string>
    <key>CFBundleDisplayName</key>
    <string>Watchtower</string>
    <key>CFBundlePackageType</key>
    <string>APPL</string>
    <key>CFBundleVersion</key>
    <string>$VERSION</string>
    <key>CFBundleShortVersionString</key>
    <string>$VERSION</string>
    <key>LSMinimumSystemVersion</key>
    <string>14.0</string>
    <key>NSHighResolutionCapable</key>
    <true/>
    <key>NSMicrophoneUsageDescription</key>
    <string>Watchtower uses the microphone to record your side of meetings and to take voice dictation, transcribed locally.</string>
    <key>NSAudioCaptureUsageDescription</key>
    <string>Watchtower records meeting audio (other participants) to transcribe it locally. Audio never leaves this Mac.</string>
    <key>LSUIElement</key>
    <false/>
    <!-- Layered with SingleInstanceGuard.swift: keep LaunchServices from launching a second instance of this bundle.
         Per-app-bundle, not per-bundle-id — it does not cover a second on-disk copy sharing the identifier. -->
    <key>LSMultipleInstancesProhibited</key>
    <true/>
    <key>NSAppTransportSecurity</key>
    <dict>
        <key>NSAllowsArbitraryLoads</key>
        <false/>
        <!-- Pages only, for the agent browser: the owner can allow a site that has no https (#3215).
             The app's other web views load nothing from the network by their own rules. -->
        <key>NSAllowsArbitraryLoadsInWebContent</key>
        <true/>
    </dict>
    <!-- The in-process type an Inbox folder is dragged as (InboxFolderMenu.swift's
         UTType.inboxFolder); declared so LaunchServices knows the exported type. -->
    <key>UTExportedTypeDeclarations</key>
    <array>
        <dict>
            <key>UTTypeIdentifier</key>
            <string>com.watchtower.inbox-folder</string>
            <key>UTTypeDescription</key>
            <string>Watchtower Inbox folder</string>
            <key>UTTypeConformsTo</key>
            <array>
                <string>public.data</string>
            </array>
        </dict>
    </array>
    <key>CFBundleURLTypes</key>
    <array>
        <dict>
            <key>CFBundleURLName</key>
            <string>Watchtower OAuth Callback</string>
            <key>CFBundleURLSchemes</key>
            <array>
                <string>watchtower-auth</string>
            </array>
        </dict>
    </array>
    <key>INIntentsSupported</key>
    <array/>
    <key>NSUserActivityTypes</key>
    <array/>
    <key>NSCoreSpotlightContinuation</key>
    <false/>
    <key>CSSupportsSearchableItems</key>
    <false/>
    <key>NSSupportsAutomaticTermination</key>
    <false/>
    <key>NSSupportsSuddenTermination</key>
    <false/>
</dict>
</plist>
PLIST

# Copy icon if exists
if [ -f "$DESKTOP_DIR/Resources/AppIcon.icns" ]; then
    cp "$DESKTOP_DIR/Resources/AppIcon.icns" "$APP_BUNDLE/Contents/Resources/"
    /usr/libexec/PlistBuddy -c "Add :CFBundleIconFile string AppIcon" "$APP_BUNDLE/Contents/Info.plist"
fi

# Stamp the flavor into the bundle so the app itself knows which build it is.
# UpdateService reads this key to keep a flavored build (dev, or a local
# non-release profile build) off the public release feed. Absent on the public
# build — its Info.plist stays byte-identical to the pre-flavor layout.
if [ -n "$FLAVOR" ]; then
    /usr/libexec/PlistBuddy -c "Add :WTBuildFlavor string $FLAVOR" "$APP_BUNDLE/Contents/Info.plist"
fi

# The design gallery is a developer window of its own and never ships: fail
# if anything of it reached the assembled bundle — the app target depending on
# the catalog, a gallery file or resource bundle, or a gallery symbol in the
# main executable. Plain `nm` (the binary is still unstripped here): internal
# app types are absent from `nm -gU` on a release build. The same symbol
# pattern must match the gallery's own binary (built into the same bin path by
# the full `swift build` above), or the check proves nothing.
# BEGIN gallery-bundle-guard
GALLERY_SYMBOLS='DesignKitCatalog|CatalogPage|GalleryRootView|DesignSystemGallery'

# has_gallery_symbols <binary> — 0 = found, 1 = clean, 2 = nm failed.
# The symbol table goes through a temp file: a debug app's runs to ~90 MB.
has_gallery_symbols() {
    local syms rc=1
    syms=$(mktemp)
    if ! nm "$1" > "$syms" 2>&1; then
        echo "ERROR: nm failed on $1:" >&2
        head -n 5 "$syms" >&2
        rc=2
    elif grep -E "$GALLERY_SYMBOLS" "$syms" >/dev/null; then
        rc=0
    fi
    rm -f "$syms"
    return "$rc"
}

# check_app_target_deps — `swift package dump-package` JSON on stdin; fails
# unless the WatchtowerDesktop target exists and depends on neither gallery
# target.
check_app_target_deps() {
    local deps
    if ! deps=$(jq -er '[.targets[] | select(.name == "WatchtowerDesktop")] | if length == 1 then .[0].dependencies[] | (.byName // .target // .product)[0] else error("WatchtowerDesktop target not found") end'); then
        echo "ERROR: could not read the WatchtowerDesktop target's dependencies from the package" >&2
        return 1
    fi
    if printf '%s\n' "$deps" | grep -Ex 'DesignKitCatalog|DesignGallery' >/dev/null; then
        echo "ERROR: the WatchtowerDesktop target depends on the design gallery:" >&2
        printf '%s\n' "$deps" | grep -Ex 'DesignKitCatalog|DesignGallery' >&2
        return 1
    fi
}

# check_no_gallery <bundle> [<gallery-binary>] — the gallery binary is the
# positive control; when it is absent the control is skipped, said aloud.
check_no_gallery() {
    local bundle="$1" control="${2:-}" exe="$1/Contents/MacOS/WatchtowerDesktop" leaked rc
    leaked=$(find "$bundle" \( -name 'DesignGallery*' -o -name '*DesignKitCatalog*' \))
    if [ -n "$leaked" ]; then
        echo "ERROR: the design gallery leaked into the app bundle:" >&2
        printf '%s\n' "$leaked" >&2
        return 1
    fi
    if [ -n "$control" ] && [ -f "$control" ]; then
        rc=0; has_gallery_symbols "$control" || rc=$?
        if [ "$rc" -ne 0 ]; then
            echo "ERROR: the gallery symbol check does not match the gallery's own binary $control (rc=$rc) — the pattern is stale" >&2
            return 1
        fi
    else
        echo "    WARNING: no gallery binary at '${control}' — gallery symbol check runs without its positive control" >&2
    fi
    rc=0; has_gallery_symbols "$exe" || rc=$?
    case "$rc" in
        0) echo "ERROR: gallery symbols found in $exe" >&2; return 1 ;;
        1) return 0 ;;
        *) return 1 ;;
    esac
}
# END gallery-bundle-guard
swift package dump-package | check_app_target_deps || exit 1
check_no_gallery "$APP_BUNDLE" "$(swift build -c release --arch arm64 --show-bin-path)/DesignGallery" || exit 1

# Code sign — one path for dev and release.
# TCC pins permission grants (mic, system audio) to the app's code signature. An
# ad-hoc signature has no designated requirement, so the grant keys off the
# bundle's cdhash — which changes every build (the Go binary embeds
# BuildDate/Commit via ldflags). New cdhash → "different app" → grant lost.
# A stable identity keeps grants across rebuilds, so prefer one:
#   1. explicit $CODESIGN_IDENTITY (on release builds a set-but-unusable
#      identity is a hard error — never silently substituted),
#   2. else a single auto-detected "Developer ID Application" identity,
#   3. else ad-hoc (grants will NOT survive rebuilds) with a cause-accurate warning.
# BEGIN signing-identity-selection (extracted verbatim by scripts/tests/test-build-app-signing.sh)
SIGN_IDENTITY="-"
ADHOC_REASON=""
# Dev builds skip the trusted timestamp (--timestamp=none): Developer ID
# signing requests a network timestamp by default, which would hard-fail an
# offline `make app-dev`. Identity and designated requirement are unchanged,
# so TCC grant stability is unaffected. Release builds keep the secure
# timestamp (required for notarization).
TIMESTAMP_FLAG=""
if $DEV_MODE; then
    TIMESTAMP_FLAG="--timestamp=none"
fi
# One `security` invocation serves both the explicit check and auto-detect.
# Capture stdout+stderr and the exit code so a failed lookup (locked/broken
# keychain) is distinguishable from "no certificate installed".
FIND_IDENTITY_RC=0
FIND_IDENTITY_OUTPUT=$(security find-identity -v -p codesigning 2>&1) || FIND_IDENTITY_RC=$?

if [ "$FIND_IDENTITY_RC" -ne 0 ]; then
    if [ -n "${CODESIGN_IDENTITY:-}" ] && ! $DEV_MODE; then
        echo "ERROR: CODESIGN_IDENTITY '$CODESIGN_IDENTITY' is set but the keychain lookup failed (security find-identity exit $FIND_IDENTITY_RC):"
        echo "$FIND_IDENTITY_OUTPUT"
        exit 1
    fi
    ADHOC_REASON="keychain identity lookup failed (security find-identity exit $FIND_IDENTITY_RC — locked or broken keychain?): $FIND_IDENTITY_OUTPUT"
elif [ -n "${CODESIGN_IDENTITY:-}" ] && printf '%s\n' "$FIND_IDENTITY_OUTPUT" | grep -qF "$CODESIGN_IDENTITY"; then
    SIGN_IDENTITY="$CODESIGN_IDENTITY"
else
    # Reaching this branch with CODESIGN_IDENTITY set means the lookup
    # succeeded but the explicit identity was NOT in it (re-tested above).
    if [ -n "${CODESIGN_IDENTITY:-}" ]; then
        if ! $DEV_MODE; then
            echo "ERROR: CODESIGN_IDENTITY '$CODESIGN_IDENTITY' not found in the keychain — refusing to substitute a different certificate on a release build."
            exit 1
        fi
        echo "WARNING: CODESIGN_IDENTITY '$CODESIGN_IDENTITY' not found in keychain — trying auto-detect."
    fi
    # sort -u: the same certificate can appear in several keychains (login +
    # System), producing identical output lines — those must count as ONE
    # identity, not trip the exactly-one gate into ad-hoc.
    DETECTED_IDENTITY=$(printf '%s\n' "$FIND_IDENTITY_OUTPUT" \
        | grep "Developer ID Application" \
        | sed -E 's/^.*"(.+)"[[:space:]]*$/\1/' \
        | sort -u || true)
    IDENTITY_COUNT=0
    if [ -n "$DETECTED_IDENTITY" ]; then
        IDENTITY_COUNT=$(printf '%s\n' "$DETECTED_IDENTITY" | wc -l | tr -d ' ')
    fi
    if [ "$IDENTITY_COUNT" -eq 1 ]; then
        SIGN_IDENTITY="$DETECTED_IDENTITY"
        echo "==> Auto-detected signing identity: $SIGN_IDENTITY"
    elif [ "$IDENTITY_COUNT" -eq 0 ]; then
        ADHOC_REASON="no \"Developer ID Application\" identity found in the keychain. Install a Developer ID Application certificate or set CODESIGN_IDENTITY for stable grants."
    else
        ADHOC_REASON="$IDENTITY_COUNT distinct \"Developer ID Application\" identities found in the keychain — ambiguous. Set CODESIGN_IDENTITY to choose one."
    fi
fi
# END signing-identity-selection

# BEGIN bridge-codesign (extracted verbatim by scripts/tests/test-build-app-bridge.sh)
# sign_bridge — signs Contents/Helpers/WatchtowerCloudBridge.app (BRIDGE_APP), called by app-codesign
# before the outer bundle. A real identity signs it with the hardened runtime and SIGNED_BRIDGE_ENTITLEMENTS
# (bridge-profile-check), then check-bridge-signing.sh must pass: the embedded profile grants the container,
# CloudKit and push for com.watchtower.desktop.cloudbridge, Info.plist carries that id, and the signed
# entitlements equal the merged copy and stay within the profile. Ad-hoc signs it without entitlements
# (amfid kills an ad-hoc binary that carries restricted ones): such a build has no working bridge.
sign_bridge() {
    if [ "$SIGN_IDENTITY" != "-" ]; then
        codesign --force --options runtime ${TIMESTAMP_FLAG:+"$TIMESTAMP_FLAG"} \
            --entitlements "$SIGNED_BRIDGE_ENTITLEMENTS" --sign "$SIGN_IDENTITY" "$BRIDGE_APP"
        HUB_CONTAINER="$HUB_CONTAINER" CLOUDKIT_ENV="$CLOUDKIT_ENV" \
            "$SCRIPT_DIR/check-bridge-signing.sh" "$BRIDGE_APP" "$SIGNED_BRIDGE_ENTITLEMENTS" || exit 1
    else
        echo "    WARNING: CloudKit bridge signed ad-hoc without entitlements — it cannot reach iCloud in this build."
        codesign --force --sign - "$BRIDGE_APP"
    fi
}
# END bridge-codesign

# BEGIN app-codesign (extracted verbatim by scripts/tests/test-build-app-cloud.sh)
# The mobile hub needs the iCloud container, CloudKit and push entitlements.
# They are restricted: they take effect only with a real identity and an
# embedded Developer ID provisioning profile that grants them, checked and
# merged by provision-profile-check (PROVISION_PROFILE →
# Contents/embedded.provisionprofile, SIGNED_CLOUD_ENTITLEMENTS). Without a
# profile the bundle signs with the base entitlements and the hub reports
# "Needs a signed build". Ad-hoc never gets them: amfid kills an ad-hoc app
# that carries restricted entitlements. The block has no flavor logic on
# purpose — every flavor uses the same container.
#
# The CLI helper bundle (cli-helper) gets the app's profile and
# SIGNED_CLI_ENTITLEMENTS (the app's keychain access group) on the same
# branch, and the code-signing identifier "watchtower" (CLIIdentifier in
# internal/ownerconfirm), not its bundle id. Ad-hoc, or without a profile, it
# is signed with no entitlements: such a build's CLI uses dev keys.
if [ "$SIGN_IDENTITY" != "-" ]; then
    echo "==> Code signing with: $SIGN_IDENTITY"
    BUNDLE_ENTITLEMENTS="$ENTITLEMENTS"
    CLI_HELPER_SIGN_ARGS=()
    if [ -n "$PROVISION_PROFILE" ]; then
        cp "$PROVISION_PROFILE" "$APP_BUNDLE/Contents/embedded.provisionprofile"
        cp "$PROVISION_PROFILE" "$CLI_HELPER_APP/Contents/embedded.provisionprofile"
        BUNDLE_ENTITLEMENTS="$SIGNED_CLOUD_ENTITLEMENTS"
        CLI_HELPER_SIGN_ARGS=(--entitlements "$SIGNED_CLI_ENTITLEMENTS")
        echo "    Embedded provisioning profile: $PROVISION_PROFILE (iCloud/CloudKit + push + keychain access group, app and CLI helper)"
    else
        echo "    WARNING: mobile hub disabled: no provisioning profile (set WATCHTOWER_PROVISION_PROFILE) — signing with the base entitlements."
        echo "    WARNING: CLI helper signed without a keychain access group (no provisioning profile) — its database key is a dev key."
    fi
    # Inside out: the embedded frameworks (embed-frameworks) first, with our
    # identity — the hardened runtime's library validation loads only code
    # signed by the app's own team.
    for fw in "$APP_BUNDLE/Contents/Frameworks/"*.framework; do
        [ -d "$fw" ] || continue
        codesign --force --options runtime ${TIMESTAMP_FLAG:+"$TIMESTAMP_FLAG"} --sign "$SIGN_IDENTITY" "$fw"
    done
    codesign --force --options runtime ${TIMESTAMP_FLAG:+"$TIMESTAMP_FLAG"} --sign "$SIGN_IDENTITY" "$CLI_HELPER_APP/Contents/MacOS/watchtower"
    codesign --force --options runtime ${TIMESTAMP_FLAG:+"$TIMESTAMP_FLAG"} --identifier watchtower \
        ${CLI_HELPER_SIGN_ARGS[@]+"${CLI_HELPER_SIGN_ARGS[@]}"} --sign "$SIGN_IDENTITY" "$CLI_HELPER_APP"
    codesign --force --options runtime ${TIMESTAMP_FLAG:+"$TIMESTAMP_FLAG"} --sign "$SIGN_IDENTITY" "$APP_BUNDLE/Contents/MacOS/watchtower-ocr"
    # The CloudKit bridge helper (bridge-codesign), inside the outer bundle's seal.
    if [ -n "${BRIDGE_APP:-}" ]; then sign_bridge; fi
    codesign --force --options runtime ${TIMESTAMP_FLAG:+"$TIMESTAMP_FLAG"} --entitlements "$BUNDLE_ENTITLEMENTS" --sign "$SIGN_IDENTITY" "$APP_BUNDLE"
else
    echo "==> Ad-hoc code signing..."
    echo "    WARNING: $ADHOC_REASON"
    if [ -n "$PROVISION_PROFILE" ]; then
        echo "    NOTE: provisioning profile ignored: ad-hoc signing (the mobile hub needs a real identity)."
    fi
    echo "    Signing ad-hoc: TCC permission grants (microphone, system audio) will"
    echo "    NOT survive rebuilds — the grant is pinned to the bundle's cdhash,"
    echo "    which changes every build."
    for fw in "$APP_BUNDLE/Contents/Frameworks/"*.framework; do
        [ -d "$fw" ] || continue
        codesign --force --sign - "$fw"
    done
    # The CLI helper: no entitlements at all (amfid kills an ad-hoc binary
    # that carries restricted ones, and the keychain group is one).
    codesign --force --sign - "$CLI_HELPER_APP/Contents/MacOS/watchtower"
    codesign --force --sign - --identifier watchtower "$CLI_HELPER_APP"
    # The OCR helper needs no entitlement at all: never give it the app's.
    codesign --force --sign - "$APP_BUNDLE/Contents/MacOS/watchtower-ocr"
    if [ -n "${BRIDGE_APP:-}" ]; then sign_bridge; fi
    codesign --force --sign - --entitlements "$ENTITLEMENTS" "$APP_BUNDLE"
fi
# END app-codesign

# In dev mode, skip DMG/ZIP/notarization — just output the .app
if $DEV_MODE; then
    finish_staged_build
    echo ""
    echo "==> Done! (dev mode)"
    echo "    App: $APP_BUNDLE"
    echo ""
    if ! $SWAP_DEFERRED; then
        echo "    To run: open \"$APP_BUNDLE\"   (or 'make app-install' to run an installed copy)"
    fi
    finish_exit
fi

# Create DMG
echo "==> Creating DMG..."
DMG_NAME="Watchtower${FLAVOR_SUFFIX}-arm64.dmg"
DMG_PATH="$STAGE_DIR/$DMG_NAME"
DMG_STAGING="$STAGE_DIR/dmg-staging"

rm -rf "$DMG_STAGING"
mkdir -p "$DMG_STAGING"
cp -R "$APP_BUNDLE" "$DMG_STAGING/"
# No manual Applications symlink here: create-dmg's --app-drop-link creates it
# inside the image itself and errors ("File exists") on a pre-existing one.

# BEGIN make-dmg (extracted verbatim by scripts/tests/test-build-app-relay.sh)
if command -v create-dmg &>/dev/null; then
    # Pretty DMG with window layout (brew install create-dmg). Exit 2 still
    # writes the image, so it is tolerated; the `||` keeps `set -e` from
    # ending the script before the code is read.
    dmg_rc=0
    create-dmg \
        --volname "Watchtower" \
        --volicon "$APP_BUNDLE/Contents/Resources/AppIcon.icns" \
        --window-pos 200 120 \
        --window-size 600 400 \
        --icon-size 100 \
        --icon "$APP_NAME.app" 150 185 \
        --icon "Applications" 450 185 \
        --hide-extension "$APP_NAME.app" \
        --app-drop-link 450 185 \
        --no-internet-enable \
        "$DMG_PATH" \
        "$DMG_STAGING" || dmg_rc=$?
    if [ "$dmg_rc" -ne 0 ] && [ "$dmg_rc" -ne 2 ]; then
        echo "ERROR: create-dmg failed with exit code $dmg_rc"
        exit 1
    fi
    if [ ! -f "$DMG_PATH" ]; then
        echo "ERROR: create-dmg exited $dmg_rc but wrote no $DMG_PATH"
        exit 1
    fi
else
    # Fallback: hdiutil (always available on macOS) — needs the Applications
    # symlink staged manually since hdiutil won't create one.
    ln -s /Applications "$DMG_STAGING/Applications"
    hdiutil create \
        -volname "Watchtower" \
        -srcfolder "$DMG_STAGING" \
        -ov \
        -format UDZO \
        "$DMG_PATH"
fi
# END make-dmg

rm -rf "$DMG_STAGING"

# Sign the DMG itself with the app's identity, before notarization (Apple's
# order: sign, notarize, staple). Without it the image carries no signature,
# so `spctl -t open` rejects it and nothing vouches for the container; the app
# inside is signed either way. The ad-hoc branch leaves the DMG unsigned.
if [ "$SIGN_IDENTITY" != "-" ]; then
    echo "==> Signing DMG..."
    codesign --force ${TIMESTAMP_FLAG:+"$TIMESTAMP_FLAG"} --sign "$SIGN_IDENTITY" "$DMG_PATH"
    codesign --verify --strict "$DMG_PATH"
fi

DMG_SIZE=$(du -h "$DMG_PATH" | cut -f1)

# Notarize once: the DMG, the outermost container. Apple's notary records a
# ticket for every piece of code inside it (the app, its frameworks, the CLI),
# so after one wait both the DMG and the app bundle can be stapled. The ZIP is
# then made from the stapled app. Before, the ZIP was notarized, the app
# stapled, the DMG rebuilt and notarized again: two notary waits in a row.
# Trade-off: the app inside the DMG carries no ticket of its own; the DMG's
# stapled ticket covers it, and Gatekeeper finds the app's ticket online.
if [ "$SIGN_IDENTITY" != "-" ] && [ -n "$NOTARIZE_PROFILE" ]; then
    echo "==> Notarizing DMG (covers the app inside)..."
    xcrun notarytool submit "$DMG_PATH" \
        --keychain-profile "$NOTARIZE_PROFILE" \
        --wait

    echo "==> Stapling DMG and app bundle..."
    xcrun stapler staple "$DMG_PATH"
    xcrun stapler staple "$APP_BUNDLE"
    xcrun stapler validate "$DMG_PATH"
    xcrun stapler validate "$APP_BUNDLE"
else
    if [ "$SIGN_IDENTITY" = "-" ]; then
        echo "==> Skipping notarization (ad-hoc signing)"
    else
        echo "==> Skipping notarization (NOTARIZE_PROFILE not set)"
    fi
fi

# Create ZIP (used by auto-update + install script) — from the stapled app on
# the notarized branch.
echo "==> Creating ZIP..."
ZIP_NAME="Watchtower-${VERSION}${FLAVOR_SUFFIX}-arm64.zip"
cd "$STAGE_DIR"
rm -f "$ZIP_NAME"
ditto -c -k --keepParent "$APP_NAME.app" "$ZIP_NAME"
ZIP_SIZE=$(du -h "$ZIP_NAME" | cut -f1)
DMG_SIZE=$(du -h "$DMG_PATH" | cut -f1) # after the staple

# BEGIN cli-zip (extracted verbatim by scripts/tests/test-build-app-relay.sh)
# The CLI-only Mac download (Go hub, a headless host): the app's signed CLI
# helper bundle, "Watchtower CLI.app" (cli-helper), with its profile and
# keychain access group. Only on the signed, notarized branch: the helper was
# in the notarized DMG (inside the app), so its ticket exists, and a bundle,
# unlike a bare Mach-O, can carry it stapled. A copy is stapled and zipped, so
# the app keeps the exact bytes its own ZIP and DMG carry. The ad-hoc branch
# makes none.
CLI_ZIP_NAME=""
if [ "$SIGN_IDENTITY" != "-" ] && [ -n "$NOTARIZE_PROFILE" ]; then
    CLI_ZIP_NAME="Watchtower-CLI-${VERSION}${FLAVOR_SUFFIX}-arm64.zip"
    echo "==> Creating CLI zip..."
    CLI_ZIP_STAGING="$STAGE_DIR/cli-zip-staging"
    rm -rf "$CLI_ZIP_STAGING" "$CLI_ZIP_NAME"
    mkdir -p "$CLI_ZIP_STAGING"
    ditto "$CLI_HELPER_APP" "$CLI_ZIP_STAGING/Watchtower CLI.app"
    xcrun stapler staple "$CLI_ZIP_STAGING/Watchtower CLI.app"
    xcrun stapler validate "$CLI_ZIP_STAGING/Watchtower CLI.app"
    ditto -c -k --keepParent "$CLI_ZIP_STAGING/Watchtower CLI.app" "$CLI_ZIP_NAME"
    rm -rf "$CLI_ZIP_STAGING"
fi
# END cli-zip

# Generate checksums
echo "==> Generating checksums..."
# Flavored builds get a flavored manifest so artifacts moved out of build/
# stay self-describing; the default name is a contract with install.sh.
CHECKSUMS="$STAGE_DIR/checksums${FLAVOR_SUFFIX}.txt"
shasum -a 256 "$DMG_NAME" "$ZIP_NAME" ${CLI_ZIP_NAME:+"$CLI_ZIP_NAME"} > "$CHECKSUMS"

finish_staged_build
echo ""
echo "==> Done!"
echo "    App:  $APP_BUNDLE"
echo "    DMG:  $OUT_DIR/$DMG_NAME ($DMG_SIZE)"
echo "    ZIP:  $OUT_DIR/$ZIP_NAME ($ZIP_SIZE)  ← auto-update"
if [ -n "$CLI_ZIP_NAME" ]; then
    echo "    CLI:  $OUT_DIR/$CLI_ZIP_NAME  ← CLI-only Mac"
fi
echo "    SHA:  $OUT_DIR/$(basename "$CHECKSUMS")"
if [ -n "$NOTARIZE_PROFILE" ] && [ "$SIGN_IDENTITY" != "-" ]; then
    echo "    Notarized & stapled ✓"
fi
echo ""
echo "    Contents:"
echo "      - WatchtowerDesktop (GUI app)"
echo "      - watchtower (CLI — Contents/Helpers/Watchtower CLI.app)"
echo ""
echo "    To install: open DMG → drag Watchtower to Applications"
finish_exit
