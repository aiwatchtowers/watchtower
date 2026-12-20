#!/bin/bash
# Prints the relay origin a phone build carries, read from a file OUTSIDE the
# repo (the repo is public).
#
#   relay-origin.sh testflight <origin file> [<dark>]
#   relay-origin.sh appstore <origin file> <testflight origin file>
#
# testflight (make mobile-testflight; ask #1156): every TestFlight build talks
# to the staging relay. <dark> = 1 prints nothing and succeeds: a deliberately
# dark TestFlight build.
# appstore (make mobile-appstore; ask #2814): the App Store build talks to the
# production relay. It has no dark mode (a dark App Store build is a plain
# make mobile-archive), and an origin equal to the TestFlight one is refused,
# so the staging relay never reaches App Store review.
#
# The file holds one line, https://host or https://host:port, with no path.
# Surrounding blank space and blank lines are trimmed. A missing file or any
# other content fails, so a build never goes out dark by accident.
set -euo pipefail

usage="usage: relay-origin.sh testflight <origin file> [<dark>] | appstore <origin file> <testflight origin file>"
build="${1:?$usage}"
file="${2:?$usage}"
case "$build" in
testflight)
	dark="${3:-}"
	var=RELAY_TESTFLIGHT_ORIGIN_FILE
	what="the staging relay's origin (every TestFlight build talks to it, ask #1156)"
	;;
appstore)
	dark=""
	other="${3:?$usage}"
	var=RELAY_APPSTORE_ORIGIN_FILE
	what="the production relay's origin (the App Store build talks to it, ask #2814)"
	;;
*)
	echo "$usage" >&2
	exit 2
	;;
esac

if [ "$dark" = "1" ]; then
	echo "RELAY_TESTFLIGHT_DARK=1: this TestFlight build carries no relay origin (dark)." >&2
	exit 0
fi

# read_origin <file>: the file's one origin, or a failure with the reason.
read_origin() {
	local f="$1" o lines host='[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?'
	o="$(sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//' "$f" | grep -v '^$' || true)"
	lines="$(printf '%s' "$o" | grep -c '' || true)"
	if [ "$lines" != "1" ] || ! printf '%s\n' "$o" | grep -Eqx "https://${host}(:[0-9]{1,5})?"; then
		{
			echo "error: $f must hold one origin, https://host or https://host:port, with no path,"
			echo "  query or trailing slash (for example https://relay.example.com)."
		} >&2
		return 1
	fi
	printf '%s\n' "$o"
}

if [ ! -f "$file" ]; then
	{
		echo "error: no relay origin for the $build build: $file not found."
		echo "  Create the file with $what on one line, for example:"
		echo "    mkdir -p \"\$(dirname '$file')\" && echo 'https://relay.example.com' > '$file'"
		echo "  or point $var=<path> at another file."
		if [ "$build" = testflight ]; then
			echo "  To upload a dark build on purpose, pass RELAY_TESTFLIGHT_DARK=1."
		else
			echo "  A dark App Store build is make mobile-archive."
		fi
	} >&2
	exit 1
fi

origin="$(read_origin "$file")"

if [ "$build" = appstore ] && [ -f "$other" ]; then
	staging="$(read_origin "$other" 2>/dev/null || true)"
	if [ -n "$staging" ] && [ "$(printf '%s' "$staging" | tr 'A-Z' 'a-z')" = "$(printf '%s' "$origin" | tr 'A-Z' 'a-z')" ]; then
		{
			echo "error: $file names the same origin as the TestFlight file $other ($origin)."
			echo "  The App Store build talks to the production relay, never to staging."
		} >&2
		exit 1
	fi
fi

printf '%s\n' "$origin"
