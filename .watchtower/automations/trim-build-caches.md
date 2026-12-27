---
name: Чистка сборок и кэша линта
summary: Удаляет старые сборки влитых worktree и кэш линта
trigger:
  schedule: "0 7,19 * * *"
missed: run_once
concurrency: 1
permissions:
  - shell:"bash scripts/trim-lint-caches.sh"
budget: { tokens: 1000, minutes: 15 }
---
Дважды в сутки запускает scripts/trim-lint-caches.sh из main.

```js
const r = shell("bash scripts/trim-lint-caches.sh");
log((r.stdout || "").trim().slice(-1500));
if (r.status !== "dry_run" && r.exit_code !== 0) {
  throw new Error("Чистка упала, код " + r.exit_code + ": " + (r.stderr || "").trim().slice(-500));
}
```
