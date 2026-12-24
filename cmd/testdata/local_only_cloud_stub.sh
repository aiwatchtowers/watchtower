#!/bin/sh
# The fake claude and codex of the local-only proof (cloudFakes): a run links to it
# as <dir>/bin/claude and <dir>/bin/codex. It records all a start was given and
# answers with the first reply whose text that holds; a warm session gets one for
# each message. One file for every run: macOS checks a new program at its first start.
d=${0%/bin/*}
kind=${0##*/}
if [ "$1" = --version ]; then echo 'codex-cli 0.166.0'; exit; fi
i=1000
while ! mkdir "$d/call.$i" 2>/dev/null; do i=$((i+1)); done
c="$d/call.$i"
echo "$kind" > "$c/kind"
echo $$ > "$c/pid"
for a in "$@"; do printf '%s\n' "$a"; done > "$c/argv"
env > "$c/env"
k=0
for a in "$@"; do
  case "$a" in
  /*) p=$a ;;
  *=\"/*\") p=${a#*=\"}; p=${p%\"} ;;
  *=/*) p=${a#*=} ;;
  *) continue ;;
  esac
  k=$((k+1))
  if [ -d "$p" ]; then
    find "$p" -type f -size -512k -not -path '*/.git/*' -exec cat {} + > "$c/file.$k" 2>/dev/null
    find "$p" -type f -size +511k -not -path '*/.git/*' >> "$c/skipped" 2>&1
  elif [ -r "$p" ]; then cat "$p" > "$c/file.$k" 2>/dev/null
  elif [ -e "$p" ]; then echo "$p" >> "$c/skipped"; fi
done
[ -n "$CODEX_HOME" ] && cat "$CODEX_HOME/config.toml" "$CODEX_HOME"/*.md > "$c/file.home" 2>/dev/null
if ! [ . -ef "$d/temp" ]; then # the machine's own temp folder is no part of the run
  find . -maxdepth 3 -type f -size -512k -not -path './.git/*' -exec cat {} + > "$c/file.cwd" 2>/dev/null
  find . -type f -not -path './.git/*' \( -size +511k -o -path './*/*/*/*' \) >> "$c/skipped" 2>&1
fi
rf=$(cat "$c"/argv "$c"/file.* 2>/dev/null | sed -n 's/.*"--automation-ready-file", *"\([^"]*\)".*/\1/p' | head -n 1)
[ -n "$rf" ] && : > "$rf"
reply() {
  for r in "$d"/replies/"$kind".*.has; do
    if grep -qF -f "$r" "$c"/argv "$c"/stdin "$c"/file.* 2>/dev/null; then cat "${r%.has}.out"; return; fi
  done
}
case " $* " in
*" --input-format "*)
  while IFS= read -r line; do
    printf '%s\n' "$line" >> "$c/stdin"
    case "$line" in *'"type":"user"'*) reply ;; esac
  done ;;
*) cat > "$c/stdin"; reply ;;
esac
