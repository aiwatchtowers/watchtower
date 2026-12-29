---
name: "CI: время пайплайнов против роста тестов"
summary: "Следит, чтобы CI не замедлялся быстрее тестов"
trigger:
  schedule: "0 9 */2 * *"
missed: run_once
concurrency: 1
artifacts: living
permissions:
  - shell:"gh run list --status completed --limit 400 --json databaseId,workflowName,event,headBranch,conclusion,createdAt,startedAt,updatedAt,url"
  - shell:"git grep -c -e ^func.Test"
  - shell:"git grep -c -e @Test -e func.test"
  - session:start
outputs: [inbox]
budget: { tokens: 5000, minutes: 5 }
pause_timeout_hours: 72
---
Раз в два дня, в 9:00, считает время успешных прогонов GitHub Actions (push в main и PR, по каждому workflow) и число тестов (Go + Swift).
Сравнивает медиану за последние 2 дня с медианой за 14 дней до этого.

Проблема — это одно из двух:
- время растёт быстрее числа тестов: рост времени больше 10% и больше роста тестов плюс 15% запаса на шум;
- медиана за 2 дня дольше жёсткого лимита (`LIMIT_MIN` в скрипте).

Если всё в порядке, просто обновляется одна карточка в Inbox. Если есть проблема, запускается одна сессия в воркбенче: она ищет, что замедлилось, и предлагает решения через ask. Код она не меняет. Тот же регресс не поднимается повторно, пока не станет заметно хуже (ещё +10%).

```js
const KEY = "ci-health";
const LIMIT_MIN = 15;      // жёсткий лимит, минут
const NOISE = 0.15;        // запас на шум раннеров
const MIN_GROWTH = 0.10;   // меньший рост не считаем
const RECENT_DAYS = 2;
const BASE_DAYS = 14;
const DAY = 86400000;
const now = Date.now();

const RUNS_CMD = "gh run list --status completed --limit 400 --json databaseId,workflowName,event,headBranch,conclusion,createdAt,startedAt,updatedAt,url";
const GO_CMD = "git grep -c -e ^func.Test";
const SWIFT_CMD = "git grep -c -e @Test -e func.test";

function fmtMin(m) { return m === null ? "—" : m.toFixed(1) + " мин"; }
function fmtPct(g) { return g === null ? "—" : (g >= 0 ? "+" : "") + Math.round(g * 100) + "%"; }
function median(a) {
  if (!a.length) return null;
  const s = a.slice().sort(function (p, q) { return p - q; });
  const m = Math.floor(s.length / 2);
  return s.length % 2 ? s[m] : (s[m - 1] + s[m]) / 2;
}
// В пробном прогоне shell() ничего не запускает и отвечает {status: "dry_run"}.
function isDry(r) { return r && r.status === "dry_run"; }

// --- Тесты ---
function countTests(cmd, keep) {
  const r = shell(cmd);
  if (isDry(r)) return 0;
  if (r.exit_code !== 0 && r.exit_code !== 1) throw new Error(cmd + ": " + String(r.stderr || "").slice(0, 300));
  let n = 0;
  String(r.stdout || "").split("\n").forEach(function (line) {
    const i = line.lastIndexOf(":");
    if (i <= 0) return;
    if (keep(line.slice(0, i))) n += parseInt(line.slice(i + 1), 10) || 0;
  });
  return n;
}
const goTests = countTests(GO_CMD, function (p) { return /_test\.go$/.test(p); });
const swiftTests = countTests(SWIFT_CMD, function (p) { return /\.swift$/.test(p) && /Test/.test(p); });
const totalTests = goTests + swiftTests;

let snaps = (state.get("snaps") || []).filter(function (s) { return now - Date.parse(s.at) < 40 * DAY; });
const targetT = now - (RECENT_DAYS + BASE_DAYS / 2) * DAY;
let ref = null;
snaps.forEach(function (s) {
  const t = Date.parse(s.at);
  if (now - t < 4 * DAY) return;
  if (!ref || Math.abs(t - targetT) < Math.abs(Date.parse(ref.at) - targetT)) ref = s;
});
const testGrowth = ref && ref.total > 0 && totalTests > 0 ? totalTests / ref.total - 1 : null;
const tg = testGrowth === null ? 0 : testGrowth;

// --- Прогоны CI ---
const rr = shell(RUNS_CMD);
let runs = [];
if (!isDry(rr)) {
  if (rr.exit_code !== 0) throw new Error("gh run list: " + String(rr.stderr || "").slice(0, 300));
  runs = JSON.parse(rr.stdout || "[]");
}
let actionsUrl = "";
const groups = {};
runs.forEach(function (x) {
  if (!actionsUrl && x.url) actionsUrl = String(x.url).replace(/\/runs\/.*$/, "");
  if (x.conclusion !== "success") return;
  const kind = x.event === "push" && (x.headBranch === "main" || x.headBranch === "master") ? "main"
    : x.event === "pull_request" ? "PR" : null;
  if (!kind) return;
  const start = Date.parse(x.startedAt), end = Date.parse(x.updatedAt), created = Date.parse(x.createdAt);
  if (!(end > start)) return;
  const age = now - created;
  const k = x.workflowName + " · " + kind;
  const g = groups[k] || (groups[k] = { key: k, workflow: x.workflowName, kind: kind, recent: [], base: [] });
  const min = (end - start) / 60000;
  if (age <= RECENT_DAYS * DAY) g.recent.push(min);
  else if (age <= (RECENT_DAYS + BASE_DAYS) * DAY) g.base.push(min);
});
log("Прогонов прочитано: " + runs.length + ", групп: " + Object.keys(groups).length + ", тестов: " + totalTests);

// --- Оценка ---
const raised = state.get("raised") || {};
const items = [], problems = [], toRaise = [];
Object.keys(groups).sort().forEach(function (k) {
  const g = groups[k];
  if (!g.recent.length && !g.base.length) return;
  const rm = median(g.recent), bm = median(g.base);
  const enough = g.recent.length >= 3 && g.base.length >= 5;
  const growth = enough ? rm / bm - 1 : null;
  const overLimit = rm !== null && g.recent.length >= 2 && rm > LIMIT_MIN;
  const outpace = growth !== null && growth > MIN_GROWTH && growth > tg + NOISE;
  const it = { key: k, workflow: g.workflow, kind: g.kind, recent: rm, base: bm, growth: growth,
    nRecent: g.recent.length, nBase: g.base.length, overLimit: overLimit, outpace: outpace, enough: enough };
  items.push(it);
  if (overLimit || outpace) {
    problems.push(it);
    const prev = raised[k];
    const again = !prev || (growth !== null && growth >= (prev.growth || 0) + 0.10) || (overLimit && !prev.overLimit);
    if (again) toRaise.push(it);
  } else if (enough) {
    delete raised[k];
  }
});

// --- Сессия разбора ---
let sessionNote = "";
if (toRaise.length) {
  const data = toRaise.map(function (it) {
    return { workflow: it.workflow, type: it.kind, base_median_min: it.base === null ? null : +it.base.toFixed(1),
      recent_median_min: +it.recent.toFixed(1), time_growth: fmtPct(it.growth),
      over_limit: it.overLimit, runs_recent: it.nRecent, runs_base: it.nBase };
  });
  const prompt = "Автоматизация мониторинга CI нашла замедление. Цель: с ростом числа тестов время пайплайнов не должно расти.\n\n" +
    "Тестов сейчас: " + totalTests + " (Go " + goTests + ", Swift " + swiftTests + "), рост тестов: " +
    (testGrowth === null ? "нет истории" : fmtPct(testGrowth)) + ". Жёсткий лимит: " + LIMIT_MIN + " мин.\n" +
    "Медиана успешных прогонов за последние " + RECENT_DAYS + " дня против " + BASE_DAYS + " дней до этого:\n" +
    JSON.stringify(data, null, 2) + "\n\n" +
    "1. Через gh run list и gh run view --json jobs найди, какие job и шаги замедлились. Отдели ожидание раннера в очереди от времени работы.\n" +
    "2. Посмотри коммиты за этот период: новые тесты, медленные пакеты, зависимости, изменения в workflow, кэш.\n" +
    "3. Предложи мне решения через ask: для каждого — что поменять, ожидаемый выигрыш в минутах и риск. Код и CI не меняй, только предлагай.";
  try {
    session({ title: "CI: разбор замедления", prompt: prompt, wait: "none" });
    toRaise.forEach(function (it) {
      raised[it.key] = { growth: it.growth, overLimit: it.overLimit, at: new Date(now).toISOString() };
    });
    sessionNote = "Запущена сессия разбора: " + toRaise.map(function (it) { return it.key; }).join(", ") + ". Предложения придут через ask.";
  } catch (e) {
    sessionNote = "Сессию запустить не удалось (" + (e && e.message ? e.message : e) + "). Попробую в следующий прогон.";
  }
} else if (problems.length) {
  sessionNote = "Эти проблемы уже разбирались и с тех пор заметно не ухудшились, поэтому новую сессию не запускаю.";
}

if (totalTests > 0) snaps.push({ at: new Date(now).toISOString(), go: goTests, swift: swiftTests, total: totalTests });
state.set("snaps", snaps);
state.set("raised", raised);

// --- Карточка ---
let mainMax = null;
items.forEach(function (it) { if (it.kind === "main" && it.recent !== null && (mainMax === null || it.recent > mainMax)) mainMax = it.recent; });

const rows = items.slice(0, 100).map(function (it) {
  let status;
  if (it.overLimit) status = { text: "выше лимита", tone: "danger" };
  else if (it.outpace) status = { text: "быстрее тестов", tone: "danger" };
  else if (!it.enough) status = { text: "мало данных", tone: "neutral" };
  else status = { text: "ок", tone: "success" };
  return [
    it.workflow,
    it.kind,
    fmtMin(it.base),
    fmtMin(it.recent),
    { text: fmtPct(it.growth), tone: it.growth !== null && it.growth > MIN_GROWTH ? "warning" : "neutral" },
    status
  ];
});

const blocks = [
  { type: "metrics", items: [
    { label: "Тестов", value: String(totalTests), hint: "Go " + goTests + " · Swift " + swiftTests },
    { label: "Рост тестов", value: fmtPct(testGrowth), hint: testGrowth === null ? "история ещё копится" : "к снимку ~9 дней назад" },
    { label: "main, медиана", value: fmtMin(mainMax), tone: mainMax !== null && mainMax > LIMIT_MIN ? "danger" : "neutral", hint: "самый долгий workflow на main за 2 дня" },
    { label: "Проблем", value: String(problems.length), tone: problems.length ? "danger" : "success" }
  ] },
  { type: "table", title: "Медиана успешных прогонов: 14 дней до → последние 2 дня",
    columns: [
      { title: "Workflow" }, { title: "Тип" },
      { title: "База", align: "trailing" }, { title: "Сейчас", align: "trailing" },
      { title: "Δ", align: "trailing" }, { title: "Статус" }
    ],
    rows: rows }
];
let note = "Проблема — если время растёт больше чем на 10% и быстрее тестов с запасом 15%, или медиана дольше " + LIMIT_MIN + " мин.";
if (testGrowth === null) note += " Истории тестов пока нет: первые дни время сравнивается без поправки на рост тестов.";
if (sessionNote) note += "\n\n" + sessionNote;
blocks.push({ type: "text", markdown: note });

const card = {
  key: KEY,
  title: problems.length ? "CI: замедление в " + problems.length + " workflow" : "CI в норме: время не растёт быстрее тестов",
  priority: problems.length ? "high" : "low",
  blocks: blocks
};
if (actionsUrl) {
  card.link = actionsUrl;
  card.actions = [{ label: "Открыть Actions", open: actionsUrl, primary: false }];
}
output.inbox(card);
```
