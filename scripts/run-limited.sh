#!/usr/bin/env bash
# Runs a command and ends it, with every process it started, when it is still
# running after a number of seconds. The local `swift test` recipes run under
# it (Makefile, SWIFT_TEST_LIMIT): `swift test` has no limit of its own, and a
# test that waits for ever held a session for 2.5 hours (2026-12-29), with a
# second run behind it waiting for the first one's build lock.
#
# Usage: scripts/run-limited.sh <seconds> <command> [args...]
#
# Exit status: the command's own; 124 when the limit ended it; 129, 130 or 143
# when a HUP, INT or TERM to this script ended it; 2 for a wrong call. Ending
# means TERM (INT after an INT: SwiftPM cleans up on that one), then KILL after
# RUN_LIMITED_GRACE seconds (default 5), to the command's process tree: SwiftPM gives the test runner a process group of its
# own, so a signal to the command's group alone leaves a hung xctest alive.
# A KILL of this script cannot be caught: the command then keeps running.
#
# Compatible with bash 3.2 (macOS).

set -u

grace="${RUN_LIMITED_GRACE:-5}"
if [[ $# -lt 2 ]] || ! [[ $1 =~ ^[1-9][0-9]*$ ]] || ! [[ $grace =~ ^[0-9]+$ ]]; then
    echo "usage: run-limited.sh <seconds> <command> [args...]" >&2
    exit 2
fi
limit="$1"
shift
grace=$((10#$grace))

# Set before the command starts, so a signal in between is not lost; a child
# gets the default action back.
why=""
trap 'why="${why:-limit}"' USR1
trap 'why="${why:-hup}"' HUP
trap 'why="${why:-int}"' INT
trap 'why="${why:-term}"' TERM
# Inherited on purpose: the command runs in a background process group, and a
# terminal with `stty tostop` would stop it on its first line of output.
trap '' TTOU

# The command gets a process group of its own, so the terminal's Ctrl-C comes
# to this script alone and it chooses how the command ends. Through perl, not
# bash job control: that prints its own lines about the jobs. A background job
# starts with INT and QUIT ignored; the command gets them back.
# stdin from /dev/null: a background group that reads the terminal is stopped.
# shellcheck disable=SC2016 # perl code
perl -e 'setpgrp(0, 0); $SIG{INT} = $SIG{QUIT} = "DEFAULT"; exec { $ARGV[0] } @ARGV; die "run-limited: $ARGV[0]: $!\n"' "$@" < /dev/null &
cmd=$!
(
    # In steps, to end soon after a script that was killed: a timer left
    # behind would signal whatever process has the script's pid by then.
    while [[ $SECONDS -lt $limit ]]; do
        left=$((limit - SECONDS))
        sleep "$((left < 5 ? left : 5))"
        kill -0 "$$" 2>/dev/null || exit 0
    done
    kill -USR1 "$$"
) > /dev/null 2>&1 &
timer=$!

# Set after the command started, so the command does not inherit it: a message
# to a closed pipe (make … | head) must not end this script before it has
# ended the command.
trap '' PIPE

stop_timer() {
    pkill -TERM -P "$timer" 2>/dev/null
    kill -TERM "$timer" 2>/dev/null
    wait "$timer" 2>/dev/null
}

# Prints "p <pid>" for the command, its descendants and the members of their
# process groups, and "g <pgid>" for those groups; never this script's group.
members() {
    local own
    own="$(ps -o pgid= -p "$$" | tr -d ' ')"
    ps -Ao pid=,ppid=,pgid= | awk -v root="$cmd" -v own="$own" '
        { pgid[$1] = $3; kids[$2] = kids[$2] " " $1 }
        END {
            groups[root] = 1
            n = 1; queue[1] = root
            for (i = 1; i <= n; i++) {
                p = queue[i]
                if (p in pgid) { tree[p] = 1; if (pgid[p] != own) groups[pgid[p]] = 1 }
                m = split(kids[p], a, " ")
                for (j = 1; j <= m; j++) queue[++n] = a[j]
            }
            for (p in pgid) if (pgid[p] in groups) tree[p] = 1
            for (p in tree) print "p", p
            for (g in groups) print "g", g
        }'
}

signal_all() { # <signal>; reads the lines of members
    local kind id
    while read -r kind id; do
        if [[ $kind == g ]]; then
            kill "-$1" -- "-$id" 2>/dev/null
        else
            kill "-$1" "$id" 2>/dev/null
        fi
    done
}

# Pipes, not here-strings: bash 3.2 writes a here-string to a temporary file,
# and on a full disk the signals would then never be sent.
end_command() {
    local found pids tick=0 first=TERM
    [[ $why != int ]] || first=INT
    found="$(members)"
    pids="$(printf '%s\n' "$found" | awk '$1 == "p" { printf "%s%s", sep, $2; sep = "," }')"
    printf '%s\n' "$found" | signal_all "$first"
    # A zombie has ended; its parent has not read its status yet.
    while [[ -n $pids ]] && ps -o stat= -p "$pids" 2>/dev/null | grep -qv '^Z'; do
        tick=$((tick + 1))
        [[ $tick -le $((grace * 10)) ]] || break
        sleep 0.1
    done
    # Read again: what the tree started after the first reading is in it now.
    printf '%s\n%s\n' "$found" "$(members)" | signal_all KILL
    wait "$cmd" 2>/dev/null
}

rc=0
if [[ -z $why ]]; then
    wait "$cmd" 2>/dev/null || rc=$?
fi
# A wait that a signal interrupted leaves the command unreaped, so kill -0
# still finds it. One that ended by itself as the signal came keeps its status.
if [[ -z $why ]] || ! kill -0 "$cmd" 2>/dev/null; then
    stop_timer
    exit "$rc"
fi

end_command
stop_timer
case "$why" in
limit)
    echo "run-limited: still running after ${limit}s, ended: $*" >&2
    echo "run-limited: the limit covers the build and the wait for another run's build lock too; if tests were running, the hung one is among those the output shows as started and not finished. SWIFT_TEST_LIMIT=<seconds> changes the limit." >&2
    exit 124
    ;;
hup) exit 129 ;;
int) exit 130 ;;
*) exit 143 ;;
esac
