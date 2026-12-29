---
name: Чистка сборок и Go-кешей
summary: Чистит Go-кеши старше 6 часов и сборки влитых worktree
trigger:
  schedule: "0 7,19 * * *"
missed: run_once
concurrency: 1
permissions:
  - shell:"{ echo \"$HOME/Library/Caches/go-build\"; git worktree list --porcelain | sed -n 's|^worktree ||p' | sed 's|$|/.build/go-lint|'; } | while IFS= read -r d; do [ -d \"$d\" ] && [ ! -L \"$d\" ] || continue; find \"$d\" -mindepth 2 -maxdepth 2 -path '*/[0-9a-f][0-9a-f]/*-[ad]' -mmin +360 -exec sh -c 'du -sk \"$@\" 2>/dev/null; rm -rf -- \"$@\"' sh {} + | awk -v d=\"$d\" '{k += $1} END {print int(k / 1024) \" MB \" d}'; done"
  - shell:"bash scripts/trim-lint-caches.sh"
outputs: [inbox]
budget: { tokens: 1000, minutes: 30 }
---
Дважды в сутки удаляет записи Go-кешей, которыми не пользовались больше
6 часов (общий кеш go-build и кэш линта во всех worktree), затем запускает
scripts/trim-lint-caches.sh, который убирает старые Swift-сборки влитых
worktree. В Inbox приходит карточка с освобождённым местом.

```js
const goRun = shell("{ echo \"$HOME/Library/Caches/go-build\"; git worktree list --porcelain | sed -n 's|^worktree ||p' | sed 's|$|/.build/go-lint|'; } | while IFS= read -r d; do [ -d \"$d\" ] && [ ! -L \"$d\" ] || continue; find \"$d\" -mindepth 2 -maxdepth 2 -path '*/[0-9a-f][0-9a-f]/*-[ad]' -mmin +360 -exec sh -c 'du -sk \"$@\" 2>/dev/null; rm -rf -- \"$@\"' sh {} + | awk -v d=\"$d\" '{k += $1} END {print int(k / 1024) \" MB \" d}'; done");
const buildRun = shell("bash scripts/trim-lint-caches.sh");

function size(mb) {
  return mb >= 1024 ? (mb / 1024).toFixed(1).replace(".", ",") + " ГБ" : mb + " МБ";
}
function failure(r) {
  if (r.status === "dry_run" || r.exit_code === 0) return "";
  return "код " + r.exit_code + ": " + (r.stderr || "").trim().slice(-500);
}

const goOut = (goRun.stdout || "").trim();
const buildOut = (buildRun.stdout || "").trim();
log(goOut.slice(-1500));
if ((goRun.stderr || "").trim()) log("Go-кеши, ошибки: " + goRun.stderr.trim().slice(-500));
log(buildOut.slice(-1500));

const rows = [];
let goMb = 0;
goOut.split("\n").forEach(function (line) {
  const m = line.match(/^(\d+) MB (.+)$/);
  if (!m) return;
  const mb = Number(m[1]);
  goMb += mb;
  if (mb > 0) rows.push({ mb: mb, path: m[2] });
});
buildOut.split("\n").forEach(function (line) {
  const m = line.match(/^removed (.+): (\d+) MB$/);
  if (m) rows.push({ mb: Number(m[2]), path: m[1] });
});
const freed = buildOut.match(/freed up to (-?\d+) MB/);
const buildMb = freed ? Math.max(0, Number(freed[1])) : 0;
const total = size(goMb + buildMb);

const errors = [failure(goRun), failure(buildRun)].filter(function (e) { return e; });
if (errors.length > 0) {
  throw new Error("Чистка упала, освобождено до " + total + "; " + errors.join("; "));
}

rows.sort(function (a, b) { return b.mb - a.mb; });
output.inbox({
  title: "Чистка: освобождено до " + total,
  priority: "low",
  blocks: [
    { type: "metrics", items: [
      { label: "Всего", value: total, tone: "success" },
      { label: "Go-кеши", value: size(goMb) },
      { label: "Сборки", value: size(buildMb) }
    ] },
    { type: "list", title: "Где освободилось", empty: "Чистить было нечего",
      rows: rows.slice(0, 50).map(function (r) {
        return { title: r.path.slice(-300), badge: { text: size(r.mb) } };
      }) }
  ]
});
```
