#!/bin/bash
# The one way to start the rehearsal tool (README.md):
#
#   run.sh [-b] <copy> <step> [arguments of the step]
#
# <copy> is the name of a working copy in ~/watchtower-rehearsal. -b runs the
# step in the background band, as launchd runs the daemon.
#
# It resolves every path first and stops on an empty or missing one, compares
# the copy with every entry of the live data folder (the sandbox hides that
# list from the tool, so the tool cannot), and starts the tool in its sandbox
# with an empty environment.
set -euo pipefail

die() {
	echo "stopped: $1" >&2
	exit 2
}

# resolved <what> <path>: the real path of a folder that is there. In $(…) an
# exit ends only the subshell, so every caller adds "|| exit 2".
resolved() {
	local path
	[ -n "$2" ] || die "$1 has no path"
	path=$(/bin/realpath "$2" 2>/dev/null) || die "$1 is not there"
	[ -n "$path" ] || die "$1 has no path"
	[ -d "$path" ] || die "$1 is not a folder"
	printf '%s\n' "$path"
}

# identity <path>: device and inode, links followed.
identity() {
	/usr/bin/stat -L -f '%d:%i' "$1" 2>/dev/null || die "a file cannot be looked at"
}

# apart_from_live <live root> <copy>: stops when the live root, an entry of it
# or a workspace's database is the copy, its database or a folder above it. A
# workspace can be a link to a folder elsewhere.
apart_from_live() {
	local live=$1 path=$2 ids=" " id entry
	id=$(identity "$path/watchtower.db") || exit 2
	ids+="$id "
	while :; do
		id=$(identity "$path") || exit 2
		ids+="$id "
		[ "$path" != / ] || break
		path=$(/usr/bin/dirname "$path") || exit 2
	done
	# A folder that cannot be listed would look empty below.
	/bin/ls -A "$live" >/dev/null 2>&1 || die "the live data folder cannot be listed"
	shopt -s nullglob dotglob
	for entry in "$live" "$live"/* "$live"/*/watchtower.db; do
		id=$(identity "$entry") || exit 2
		case "$ids" in
		*" $id "*) die "the copy is the live data" ;;
		esac
	done
}

main() {
	local copy home root folder live conf app tool
	local band=()
	if [ "${1-}" = -b ]; then
		band=(/usr/sbin/taskpolicy -b)
		shift
	fi
	[ $# -ge 2 ] || die "usage: run.sh [-b] <copy> <step> [arguments of the step]"
	copy=$1
	shift
	[[ $copy =~ ^[A-Za-z0-9_-]+$ ]] || die "a copy is named by letters, digits, - and _"
	case "$copy" in
	pristine | tool | src) die "$copy is not a working copy" ;;
	esac
	[ -z "${WATCHTOWER_CONFIG_PATH+set}" ] || die "WATCHTOWER_CONFIG_PATH is set"

	# The account's home from the user database, as the tool takes it, not $HOME.
	home=$(/usr/bin/id -P | /usr/bin/cut -d: -f9) || die "the account has no home folder"
	home=$(resolved "the home folder" "$home") || exit 2
	root=$(resolved "the rehearsal folder" "$home/watchtower-rehearsal") || exit 2
	folder=$(resolved "the working copy" "$root/$copy") || exit 2
	# By identity: the volume ignores case.
	[ ! "$folder" -ef "$root/pristine" ] || die "pristine is not a working copy"
	live=$(resolved "the live data folder" "$home/.local/share/watchtower") || exit 2
	conf=$(resolved "the config folder" "$home/.config/watchtower") || exit 2
	app=$(resolved "the tool" "$root/tool/Watchtower Rehearse.app") || exit 2
	tool="$app/Contents/MacOS/watchtower-rehearse"
	[ -f "$tool" ] || die "the tool is not built"
	# The signature covers the profile and this script too.
	/usr/bin/codesign --verify --strict "$app" 2>/dev/null || die "the tool is not signed, or was changed after it"

	apart_from_live "$live" "$folder"

	cd /
	exec /usr/bin/env -i HOME="$folder" TMPDIR="$folder" ${band[@]+"${band[@]}"} \
		/usr/bin/sandbox-exec \
		-D TOOL="$tool" -D BUNDLE="$app" -D FOLDER="$folder" -D LIVE_ROOT="$live" -D CONFIG_DIR="$conf" \
		-f "$app/Contents/Resources/rehearse.sb" "$tool" "$folder" "$@"
}

# Sourced by the tests for its functions.
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
	main "$@"
fi
