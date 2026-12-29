# On This Mac Only, part two: setting up the local model, and what to do without it

Board #1369 (setup), #1370 (unavailable). Extends `2026-12-24-local-only-raw-data-design.md` ("the first version").
Mockup: `docs/design/mockups/local-llm-setup/` (`index.html`; shots `ollama`, `models`, `download`, `unavailable`).

## 1. For the owner: one page

**Problem.** On This Mac Only needs a local model. Today you have to know which one suits your Mac, download it in
Ollama and pick it from a menu. And when Ollama is not running, work waits for as long as that lasts.

**Setup.** A button **Set Up Local Model…** opens a small window with three steps:

1. **Ollama.** You install it yourself from its site. Watchtower sees when it is there and can open it.
2. **The model.** Two models, with one picked for you. Watchtower downloads it and shows the progress. You can
   close the window; the download goes on while Watchtower is open and can be continued later.
3. **A test.** One made-up question. Only if the model answers does it become your local model.

Setup never turns the main switch on and never ticks a source.

**Which Macs.** From 64 GB of memory: **Muse Glimmer 1.5**, recommended, the most accurate in our tests, and Qwen 4, the
fastest. Below 64 GB setup offers nothing and says why: the two small models we tried missed too much. You can still add a
model in Ollama yourself and pick it in the menu. Muse has run on 64 GB only: we found no 48 GB Mac to test it on.

**When the local model is unavailable.** A new menu with two choices:

- **Wait**, the default: exactly as today.
- **Send to Claude or Codex.** Watchtower asks you first. From then on, when the server or the model has been missing
  for 30 minutes without a break, work with ticked data goes to Claude or Codex until the local model is back.

While sending is allowed, an orange line names the sources that can leave. When it happens, you get one notification,
the status line says since when, and a list shows each call that was sent: time, kind of work, sources, Claude or Codex.

**What does not change.**

- Battery, a too small context, a busy, slow or hanging server, an organization's ban on local AI: the work waits, for as
  long as that lasts. The status line shows it.
- Chats and agents still get no raw text of ticked sources. Images of ticked sources still wait.
- An always-on host always waits, whatever you choose on the Mac.
- The iPhone shows nothing new.

**What to know.** What was sent cannot be taken back. After a long wait, the waiting work goes too and can use up a
noticeable part of your Claude or Codex plan's limit; choosing Wait stops it. The 30 minutes count only while the Mac is
awake and Watchtower's background service runs; they start again after sleep and login, so a login does not send data before
Ollama has started.

Setup's last step and the guide say, in the first version's words:

> Ollama may keep working data from the texts it processes in its own cache on this Mac,
> usually for 24 hours. To turn that off, set OLLAMA_KV_CACHE_DISK_SIZE=0 before Ollama starts.

**Not in this version.** Installing or updating Ollama for you, deleting models, models outside the list, another delay
than 30 minutes, a choice per source.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | The first version ships without these two additions | ask #1380 |
| D2 | "Wait" (default) or "Send to Claude or Codex"; the wizard downloads the model, the owner installs Ollama | ask #1380 |
| D3 | Sending only when the owner allowed it and the server or the model has been missing for 30 minutes without a break | ask #1382 (1) |
| D4 | Battery, too small a context, a busy model, an organization's ban: wait | ask #1382 (2) |
| D5 | Chats and agents' tools get no raw text; the always-on host always waits | ask #1382 (3) |
| D6 | 48 GB and more: Muse recommended; Qwen 4 stays in the list for 64 GB. **Outcome (2026-12-26): no 48 GB Mac was found, setup starts at 64 GB** | ask #1382 (4) |
| D7 | Small models only if they pass our test, else setup starts at 48 GB. **Outcome: they failed, setup starts at 48 GB**. **Outcome (2026-12-26): no 48 GB Mac was found, setup starts at 64 GB** | ask #1382 (5); test of 2026-12-25, section 2 |
| D8 | LOCAL-01 gets the exception of D3 | ask #1382 (6); exact text in section 6, **for the owner's review** |
| D9 | "Missing" is narrow: nothing listens at the address, or Ollama does not list the model. A server that hangs or another program at the address is not missing: the work waits | this spec, **for the owner's review** |
| D10 | The background service alone counts the 30 minutes, from the moment sending is allowed at the earliest. If it does not run, nothing is sent | this spec, **for the owner's review** |
| D11 | Sent work goes one call at a time and has no spending limit of its own | this spec, **for the owner's review** |
| D12 | A call is written to the list before it is sent; if that fails, it is not sent | this spec, **for the owner's review** |
| D13 | A new managed key lets an organization forbid the cloud choice | this spec, **for the owner's review** |
| D14 | The notification goes to the Mac only, and obeys the notification settings | this spec, **for the owner's review** |
| D15 | Ollama's own disk cache may hold data derived from ticked text. We say so in setup's last step and on the guide's privacy page, with how to turn it off. Watchtower does not check, change or delete it | follows from ask #1384 of 2026-12-25 (the first version says it in the app and the guide) |
| D16 | Pressed buttons and `llm()` in automations are sent too, not only background work. Part of LOCAL-01's new text | this spec, **for the owner's review** |
| D17 | The managed key of D13 allows sending when it is absent. An organization already set up must add it to close the choice | this spec, **for the owner's review** |
| D18 | The list of what was sent is kept for 30 days | this spec, **for the owner's review** |
| D19 | A notification that was held back (paused, not allowed) is not sent later | this spec, **for the owner's review** |
| D20 | A cloud call of ticked data has 10 minutes in all, also when a button started it. Today a button's cloud call has no limit | this spec, **for the owner's review** |
| D21 | If Muse cannot be tested on a 48 GB Mac before release, setup starts at 64 GB. **Outcome (2026-12-26): no 48 GB Mac was found, setup starts at 64 GB** | this spec, **for the owner's review** |

If refused: **D8**: section 3 is not built, setup ships alone. **D9**: a hanging server also counts, and a slow Mac may
send data although its model works. **D10**: the time counts from the first failed call, and a first call after login may
send at once. **D11**: calls run in parallel as other cloud work does. **D12**: the list may miss a call that a crash cut
short. **D13**: an organization can only forbid Claude and Codex altogether. **D14**: the phone gets it too.
**D15**: setup stays silent and only the first version's sentence remains. If the cache must be off, setup has to require
that and check it: more work, and a change to a server that other apps may use. **D16**: buttons and `llm()` fail with the
reason until the local model is back. **D17**: the choice is locked on every Mac with a managed profile until the organization
allows it. **D18**: another number, nothing else. **D19**: it is sent when notifications work again, perhaps long after the fact.
**D20**: a button's call runs as long as it likes, and all other ticked work, local too, waits behind it. **D21**: setup is offered
from 48 GB although nobody has seen Muse work there.

## 2. Setup: how it works

**One worker, one state.** The download is `watchtower ai local pull`, started by the app as a child process. Not the
daemon: the download belongs to a window the owner opened. Not Swift: the terminal and a headless host need it too.

- **Files**, beside `config.yaml`, readable by you only: `ai-local-pull.lock`; `ai-local-pull.json`, the state; and
  `ai-local-pull-<id>.cancel`, an empty file that asks for a cancel. Each download has a new id; one that is continued
  or taken over keeps it.
- **One writer per file.** Only the holder of the lock writes the state: id, model, bytes done, bytes in all, the last error
  in Ollama's words, and `running`, `done`, `failed` or `cancelled`. At most once a second, by rename. Only
  `pull --cancel` creates a cancel file. So a progress write cannot wipe out a cancel.
- **`running` with a free lock** = stopped: the app was closed or the worker crashed. No clean-up is needed.
- **A second copy** (another window, the terminal) that asks for the same model finds the lock held and follows: it
  prints the same progress. It takes over only when the state is `running` and the lock is free, and looks for the cancel
  file first. After `done`, `failed` or `cancelled` it ends with that result. Another model is refused: "Muse Glimmer 1.5 is
  already downloading".
- **Cancel Download** creates the cancel file for the id in the state, whoever runs the download. The worker looks once a
  second, stops and writes `cancelled`. If the lock is free, the cancelling command takes it and writes `cancelled` itself; it
  returns when the state is final. A failed download is put away the same way. If the download was done first, it stays
  done: the model is in Ollama, and the app does
  not go on to the test. What Ollama already has of a cancelled one stays there.
- **Clean-up.** Only a new download deletes, with the lock held: first all old cancel files, then it writes its own
  state over the old one. A late cancel for an old id matches nothing. In `done` and `cancelled` the app shows no
  download.
- **Quitting or crashing the app** closes the pipe, and the worker ends at its next line. Ollama continues a stopped
  download from where it was; after its own restart it also goes on where it was (checked with Ollama 0.40.26).
- **Limits.** None on the whole download. No progress for 5 minutes ends it as failed.

**The app** keeps the steps in a model on `AppState`, so closing the sheet or Settings loses nothing. After the download
it runs the test and saves the model, also with the sheet closed. While the sheet waits for Ollama it asks every 2
seconds; otherwise nothing polls, as today (`LocalOnlySettingsSection.swift:6-11`).

**Test and save.** `ai local test --model <name>` tests a model that is not saved yet; today the test reads the saved one
(`cmd/ai_local.go:306-313`). It keeps today's limit of 5 minutes (`ai_local.go:62`) and today's rules, battery included
(`internal/localonly/generator.go:51`). Then `ai local set --model <name>` saves it. A model already in Ollama goes
straight to the test. Setup from **Set Up…** while the switch is on works the same way: the old model serves until the save.

**Step 1.** Ollama's app is found through macOS by its bundle identifier and opened the same way; no shell, no
permission prompt. The plan confirms the identifier. An Ollama from Homebrew has no app: the screen says "Install
Ollama" until the server runs, then goes on. An address that is not on this Mac gets no request, as today
(`internal/ollama/local.go:117-124`); **Use This Mac** saves the default address with `ai local set --server ""`.

**The list** is a JSON file in the Go binary: name, tag, download size, minimum memory, smallest Ollama version, one line of
text. Two entries: `muse-glimmer-1.5:30b` (19 GB) and `qwen4:35b-a3b-nvfp4` (36 GB), both from 64 GB of memory.
Nothing is fetched. "Recommended" is the first that fits. Free space needed is the download plus 10 GB, on the disk of the
home folder. The menu shows the list's names for its models and Ollama's tags for others.

**Below 64 GB** the screen "No tested model fits this Mac" comes first, before Ollama is asked for. `pull` refuses with the
same words. A model the owner adds in Ollama is picked in the menu and gets today's checks.

**Why no small models.** Facts found in made-up texts on a 64 GB Mac, 2026-12-25 (digest, email, meeting, exact message
references): Gemma 4 12B 62/108, 21/60, 95/108, 1/21; Qwen 3.5 9B 82/99, 31/45, 70/81, 12/38; Muse 54/54, 30/30, 49/54,
30/30. Qwen 3.5 also invented tasks and reported a rejected decision as taken. All 86 answers were valid JSON.

| List and Ollama do not match | What happens |
|---|---|
| Ollama is older than the model needs | "Update Ollama", waits for the new version; another model can be chosen |
| Its version cannot be read (a private build) | Not a reason to stop: the download is tried, and Ollama's own words are shown if it refuses |
| Ollama no longer offers the tag | "Download failed" with Ollama's message; another model can be chosen |
| The model is another size by now | Progress uses Ollama's numbers |
| Ollama has newer models than our list | Not in the list; the owner adds one in Ollama and picks it in the menu, with the same checks |

**Context size.** The guard refuses less than 32,000 (`internal/localonly/generator.go:21`). By its documentation Ollama
gives a 48 GB Mac 32k ([docs](https://docs.ollama.com/context-length), read 2026-12-25); on 64 GB we measured 262,144. So
setup changes nothing. If the owner has set less in Ollama, the test fails with "context too small", and the screen names
Ollama's own slider. Ollama's MLX engine does not enforce the limit (a model set to 8k accepted 12,478 tokens), so our own
length check is the one that counts. It does not need a refusal from the server: before sending, it compares our estimate
with the context Ollama reports (`generator.go:76-78`, `:194`).

**Ollama's disk cache** (D15). Since 0.40.22 the MLX engine saves the state of processed prompts in
`~/Library/Caches/ollama/kv-v1`. We measured: files readable by the owner only, left out of Time Machine, 84 GB after about
an hour of tests. Whether text can be restored from them is not verified; we treat it as possible.

- By default it takes up to 10% of the disk, leaves 5% free, and drops entries after 24 hours. Cleaning happens only while
  Ollama runs, so old files stay when it is stopped ([FAQ](https://docs.ollama.com/faq), read 2026-12-25).
- `OLLAMA_KV_CACHE_DISK_SIZE=0`, set before Ollama starts, turns it off. We found no switch per request. The guide has the
  sentence of section 1 and gives the steps for Ollama's app (`launchctl setenv`, then restart Ollama). The plan checks
  whether they must be repeated after a
  restart of the Mac, and what happens to files already there.
- The free-space check does not count the cache, because it limits itself. The guide names the 10%.

## 3. Sending: how it works

**The setting** is `ai.local_only.when_unavailable`: `wait` or `cloud`. Missing or any other word means `wait`. It is
read from the file only, never the environment, like the rest of the section (`internal/config/config.go:658-664`). Turning
the main switch off and on again keeps it, as it keeps the ticks; the orange line is then there again.

**Counting the 30 minutes.** While sending is allowed, the switch is on and something is ticked, the daemon asks the
server once a minute whether the model is there. The question loads nothing (`CheckOnThisMac`, `internal/ollama/local.go:61-73`).

**What counts as missing.** Today a refused connection, a hanging server and another program all come back as one error
(`local.go:131-142`), and the guard calls each of them "server down" (`internal/localonly/generator.go:211-212`). The check
gets distinct results:

| Result | Missing? |
|---|---|
| Refused: nothing listens at the loopback address. If a name stands for two addresses, both refuse | **yes** |
| Ollama's list lacks the model, and Ollama answers "model … not found" when asked for it | **yes** |
| No answer in time, or a connection that breaks | no |
| An answer that is not Ollama's, an HTTP error, a list that cannot be read | no |
| The model is listed but cannot be described, or runs elsewhere; the address is not loopback | no |
| Any other error | no |

A model that the call itself has loaded does not count as missing when it is gone a moment later: the call waits (ask #1485).

"No" means that the work waits, without end if a server hangs for good. Each result gets its own reason, for the status line,
buttons and **Test**:

| Result | Text |
|---|---|
| Refused | "Local server isn't running", as today, and from now on only here |
| No answer in time | "Local server is slow to answer", today's text of the status line; now the guard's reason too |
| Connection breaks, HTTP error, not Ollama, unreadable list, model not described, any other error | "Local server gives no valid answer", **new** |

This also holds for a call that fails after it was sent, where today every such failure becomes "isn't running"
(`internal/localonly/generator.go:289-297`, `:318`). While sending is allowed, a reason that never leads to sending always says
that work waits: today's "· work has been waiting since 14:20", or "· work waits" (**new**) when nothing has waited yet. Today
the "slow" line has no such ending (`cmd/ai_local.go:160`).

- One database row holds two times: `since` and `seen` (the last look that found it missing). Only the daemon writes it;
  the CLI and the guard read it. The status line says "from 14:50" (`since` plus 30 minutes) until the 30 minutes
  are over, then "since 14:50 work can go to Claude or Codex".
- Any result that is not missing, a restart of the daemon, or a change that ends the conditions above deletes the row.
- The clock is the wall clock. If more than 2 minutes lie between two looks, or time ran backwards, `since` starts
  again. That one rule covers sleep, dark wakes, login and a changed clock.
- Sending is **open** when `since` is at least 30 minutes old and `seen` is not older than 2 minutes nor in the future.

**A call that must stay here** first tries the local model, as today. It may go to the cloud only if all of this holds:

1. The try ended with *missing* (D9), before any text was sent. Consent, policy and battery are asked earlier and end the
   call as they do now (`internal/localonly/generator.go:48-57`).
2. The choice is `cloud`, the organization allows it, this is not an always-on host, and sending is open.
3. The prompt was not shortened for the local model; a shortened one starts over in full, as today
   (`internal/localonly/select.go:205-207`).

It then takes the local model's lock, so ticked data leaves one call at a time on the whole Mac and a pressed button
still goes first (`internal/localonly/lock.go:52-94`). The wait for the lock does not use up the call's own time.

**The longest wait.** From taking the lock, a cloud call has 10 minutes in all, the wait for a free worker and a retry on the
reserve included. A local call has the same limit today (`generator.go:29-31`). So the model that came back waits at most 10
minutes for the one call that runs. A pressed button also waits up to today's 10 minutes (`lock.go:20`) and then says "The
local model is busy".

**When the 10 minutes end a cloud call.** The guard sets the limit with `digest.WithCapMark`
(`internal/digest/timeout_generator.go:137`), so the error carries the mark `errCallCap`, which `digest.HitCallCap` reads (`:131`).
That tells our own limit from a timeout the provider reports. The guard has to set the mark itself: when its limit ends the
call, the limits further in take that for the caller's deadline and add none (`:117-119`). As in the router, the mark
belongs to the attempt that runs (`internal/providerrouting/generator.go:134-144`).

- **Text not sent yet:** no mark. The work waits, nothing is counted, no list entry.
- **Text sent:** it counts as today's cloud call that hits our limit. For a waiting recap or chapters the third one ends the
  wait and the recording is skipped (`internal/meeting/save_outcome.go:116-117`, `internal/db/meeting_local_state.go:111-114`).
  Other kinds of work have no such count today: they stay due and are tried again on a later cycle. This spec adds none.

**The last check** runs in the provider's leaf, after any wait for a free worker, where `digest.CheckSend` is asked today
(`cmd/provider_policy.go:106`). It reads the setting and the row again. Source unticked meanwhile: the call goes as any
cloud call. Choice back to Wait, server back, policy changed: the call waits. Otherwise it writes the list entry and lets
the call go. A call that has already started finishes, as with every other change of this setting.

**Planned for the cloud, but the local model is back.** While sending is open, pipelines plan portions of the cloud's size
and mark each call with it. If a marked call then has to stay here, because the server is back or sending ended for another
reason, it is neither sent nor tried on the local model, whatever its length. It ends as `Waiting`, and the next cycle plans
the same work in local portions. Without the mark it would fail as "too long", and three such failures skip an item
(`internal/db/ai_local_state.go:12`). A `Waiting` is no such failure (`internal/digest/local_limit.go:180-183`), nor one of the
daemon's daily attempts (`internal/daemon/daemon.go:2084-2088`). A pressed button that hits this says "The local model is
back. Try again.", a new
reason text; the second press runs locally. A call that was not planned this way, such as an automation's `llm()`, runs on
the local model that is back.

**Waiting work, cost, quota.** Nothing is flushed. Each pipeline finds its work on its next cycle, every 15 minutes by
default (`internal/config/defaults.go:33`), in its usual portions: a digest run makes at most 25 calls (`defaults.go:85`),
recaps get 10 minutes per cycle (`internal/daemon/waiting_recaps.go:17`). A cloud failure spends no local attempt. Background
consent and the Claude ↔ Codex reserve apply. After a long outage this can use up a noticeable part of the plan's limit (D11).
Three things stop it: choosing Wait, the return of the local model, and the quota, after which the work waits. The calls appear
in Usage like all others.

**Pressed buttons** follow the same rule: before the 30 minutes they fail at once with the reason, after that they run in
the cloud. An automation's `llm()` too. `agent()` and `session()` after a raw read stay refused. **Test** never uses the cloud.

**The list of what was sent.** One entry per call to a provider: time, kind of work, sources, provider, and the outage it
belongs to. No text, no ids. A retry on the reserve is a second entry. "N items sent to Claude or Codex this week" counts
the entries of the last 7 days, so one batch of ten channels is one item. The line stays after the local model is back or
the switch is off, until the week has passed. Entries are deleted after 30 days, by the daily clean-up that exists
(`internal/daemon/local_state.go:16-31`). Kinds of work get their names from `LLMPurposeNames.swift`.

**Notification.** When the first entry of a new outage appears, the app posts one, kind `account.local_sent`, Mac only,
through `NotificationService.post`. That path never asks for permission. The app remembers the last outage it told about,
so a restart does not repeat it; if the app was closed when sending began, it tells at the next start if sending still goes on.
A notification that was held back is not sent later; the status line and the list remain.

**Always-on host.** The choice is not in the copy the Mac gives it (`internal/config/local_only_copy.go:23-30`), and the
guard there ignores the key if its own file has one. `ai local set --when-unavailable` is refused there with today's words.

**Organization.** New managed key `AllowCloudWhenLocalUnavailable`, boolean, default true; a wrong type counts as false
(POLICY-01). False: the menu shows Wait and is locked, `set` refuses `cloud`, and the guard waits. The saved choice is kept
and comes back with the policy (POLICY-03). An organization that forbids local AI never causes sending. One that forbids
Claude and Codex is obeyed by the existing check in the leaf. Sending needs the main provider to be allowed by the
organization. With only the reserve allowed, work waits.

**Older and newer versions.** An older version does not know the key, ignores it and waits; its writes keep the key in the
file (`internal/config/local_only_write.go:68-88`). So going back to an older version is safe.

## 4. Interfaces

| Command (`watchtower ai local …`) | Does |
|---|---|
| `models [--json]` | the list, judged for this Mac: installed, enough memory, recommended, Ollama's state and version, memory, free space |
| `pull <model> [--json]` | downloads or follows; one JSON line per progress step; refused if memory or disk is too small. `pull --cancel` stops it for everyone |
| `test [--model <name>]` | today's test, also for a model that is not saved |
| `set --when-unavailable wait\|cloud` | saves the choice at once; the terminal prints the orange line's text |
| `sent [--json]` | the list of the last 30 days |
| `status [--json]` | new fields: `when_unavailable`, `cloud_allowed`, `cloud_from`, `sending`, `sent_week`, `download` |

`pull` and `set` are refused under an agent, as `set` is today (`cmd/ai_local_set.go:147`). Opening Ollama and its site is
the only thing the screen does that has no command. The question before **Allow Sending** is asked by the app; in the
terminal, typing `cloud` is the answer.

**Go.** `ollama.State` gets a field with the distinct results of section 3; `CheckOnThisMac`, `CheckLocal` and `Look` fill it.
The assistant's own use of the check (`internal/agentloop/local.go:38`) does not change. `localonly.Waiting` says whether the
model was *missing*. `digest.WithCloudPlan` marks a call planned for the cloud. `localonly.Deps` gets three functions: is
sending allowed
here, the outage row, write a list entry. A context hook beside `digest.WithSendCheck` tells the last check which provider
is about to be called; every leaf calls it, the one-off commands' leaf included, which has no per-call check today
(`cmd/generator.go:52-64`). `StaysLocal` and `RoutingPreflight` answer as for a cloud call while sending is open.

**Database.** One migration, **00274**: `ai_local_outage`
(one row: `since`, `seen`) and `ai_local_sent` (`at`, `tag`, `sources`, `provider`, `outage`). New tables, nothing is
rebuilt. On an always-on host both stay local (`HostLocal`, like `ai_local_state`). They hold no account and no message id,
so an account purge has nothing to delete.

## 5. States and failures

Every state has a shot. Texts are in the mockup.

**Changed in the mockup since ask #1382.** Added: Ollama has models but none is chosen; a Mac with less than 64 GB; the
download row's other states; test failed on battery; test failed for the context; the local model is back; the organization
forbids sending; the list cannot be read; the notification when the model is missing. After the review: a hanging server
and one without a valid answer while sending is
allowed; a button pressed when the local model is just back. Then, after the test of the small
models: the lists for 32 and 16 GB are gone, the small models left the other lists, "less than 64 GB" has
a new text and comes first, "disk too small" and "test failed" no longer advise a smaller model, and "Done" has the cache sentence.

| Shot | States |
|---|---|
| `ollama` | no model yet; models but none chosen; not found; not running; did not start in 30 s; another computer; another program; organization, before and during setup |
| `models` | 64 GB; under 64 GB; disk too small; installed; Ollama too old |
| `download` | downloading; the row in Settings and its other states; app was closed; no internet; other failure; testing; test failed (no answer, battery, context); done |
| `unavailable` | wait; the question; allowed and ready; first 30 minutes; sending; back again; a button at that moment; hanging server; no valid answer; battery; organization; the list; the list cannot be read; the notification, two reasons |

**Texts added while building (2026-12-26, ask #1478).** Where the mockup says something else, these win.

| When | Text |
|---|---|
| The model has been missing for 30 minutes and sending is allowed | "Local server isn't running · since 14:50 work can go to Claude or Codex" |
| **Show** with an empty list | "Nothing was sent to Claude or Codex in the last 30 days." |
| The Mac is linked to an always-on host | The menu stays on **Wait** and cannot be changed, without a sentence of its own |
| The organization forbids sending | The menu stays on **Wait** with a lock and "Managed by your organization" |
| A download that stopped | "The download stopped before it finished. Continue goes on where it was." |
| A download that failed | "Download failed" and the reason in Ollama's or the command's words |
| A cancel that failed | "The download couldn't be cancelled."; in Settings "Download not cancelled" |
| Nobody knows if the download goes on | "The download may still be running" |
| The model is busy during the test | "The model wasn't tested"; "The local model is busy with other work. Try again in a few minutes." |
| Another program answers | "Ollama doesn't answer"; "Another program answers at `<address>`."; "Quit that program, or enter Ollama's address under Local server." |
| Setup cannot go on | "Setup can't go on", the reason, **Check Again** |
| VoiceOver | The indicators are named "Checking" and "Download" |
| The organization's rules, new row | "Sending to Claude or Codex when the local model is unavailable" |
| `ai local pull` | "`<model>` is downloaded"; "Download cancelled"; "Download failed: `<reason>`"; "Download stopped. There is no internet connection."; "`<name>` is not a tested model: use … or …"; with `--cancel` "There is no download to cancel"; refused under an agent |
| Help | "Download a tested local model with Ollama, or follow its download"; "List what was sent to Claude or Codex while the local model was missing"; for `--when-unavailable` "what happens to ticked data while the local model is unavailable: wait, or cloud to send it to Claude or Codex after 30 minutes" |

With the model missing instead of the server, the status line begins "Model isn't installed". If a policy arrives during a
download, the worker stops within a minute; it is asked again before the save.

| What goes wrong | Outcome | Test |
|---|---|---|
| Ollama stops or restarts during the download | Failed, with **Try Again**; continues | stub closes the stream, then resumes |
| No progress for 5 minutes | Failed: "The download isn't moving" | silent stub, short limit |
| No internet; disk full on the way | The two screens in `download` | stub errors |
| App quits or crashes while downloading | Worker ends; "Download stopped", **Continue** | kill the parent, then read `status` |
| Worker killed | Lock is free, the file says stopped | kill the worker |
| Two copies, same model; different models | One downloads, one follows and takes over; refused | two-process test |
| The organization forbids local AI in the middle | The worker stops, nothing is saved, the screen says why | policy set between two progress lines, and before the save |
| Ollama does not start in 30 s; is too old; memory or disk too small | The screens in `ollama` and `models`; no download starts, from the terminal either | model test, stub versions, fake memory (63, 64 GB) and free space |
| The owner's context setting is too small | The test fails and names the slider; nothing saved | stub reports 8k |
| Text too long, on a server that does not enforce its context | Not sent; skipped as too long, as today | the stub accepts everything and must get no call |
| Cancel from the other copy, at the same moment as a progress write | The worker stops, the state ends as `cancelled`, both show the model list | two-process test, many rounds |
| A follower is there at a cancel; the worker is killed right after the cancel | It never continues; the state ends as `cancelled` | two-process test, one case each |
| An old cancel file, or a late cancel for the old id | The new download goes on | leftover file; cancel with the old id |
| Cancel when no worker runs, or when the download is just done | `cancelled`; stays done, no test starts | one case each |
| State file damaged | Treated as absent; Ollama still has its part | damaged file |
| Download done, app closed before the test | Model shows as Installed; **Use This Model** goes on | model test |
| Test hangs; test cancelled | Stopped after 5 minutes; nothing saved in either case | stub, model test |
| Settings changed by another process while setup saves | Today's refusal; the test's result stays, **Try Again** saves | concurrent write |
| Daemon not running, stuck, or cannot write its row | `seen` gets old; the work waits | row 3 minutes old |
| Sleep, dark wake, login, clock forward or back at minute 29 | Counting starts again | fake clock, one case each |
| Server comes back for one look | Counting starts again | stub |
| Connection refused; not in the list, and Ollama answers "model … not found" | Missing: the time counts | one case each |
| Server hangs; connection breaks; another program; HTTP error; unreadable list; model not described; model or address elsewhere; unknown error | Not missing; waits, no row is written; the status line gives the reason of section 3 and says that work waits | one case each: the cloud stub gets no call, the text is compared, with and without waiting work |
| The model does not load; timeout on one item | Waits or fails as today | one case each: the cloud stub gets no call |
| Battery, context, busy, policy, images, unread settings, always-on host, with `cloud` chosen and the row old enough | Waits | one case each: the cloud stub gets no call |
| Choice, tick or policy changes while the call waits for the lock or a worker | The last check decides | change it between the two |
| Server is back before a call planned for the cloud, or while it waits | Neither model gets it; no attempt is counted; the next cycle uses local portions | three rounds in a row: nothing is skipped, the counters stay at 0, the fourth runs locally; a button gets the new reason |
| A cloud call hangs with the lock held | Ends after 10 minutes in all; the button waits at most as long, then "busy"; the local model goes on | hanging cloud stub, short limits, a button and a background call behind it |
| The 10 minutes end a call whose text was sent | `HitCallCap` is true; for a recap the third time ends as today: skipped, "no answer" | hanging stub three times, with and without the reserve; the fourth cycle sends nothing |
| The 10 minutes end before the text was sent | `HitCallCap` is false; the work waits, nothing is counted, no list entry | stub that never gets a free worker |
| A command fails with one of the three new reasons | The app shows the reason; a recap waits, it is not marked failed | the shared list in Go and Swift; one case per reason in the recap and Catch-Up tests |
| Two processes send at once | The lock makes it one after the other | two-process test |
| The list entry cannot be written | Not sent; the work waits; logged without text | read-only database |
| Crash after the entry, before the answer | The entry stays though the call may not have arrived; the work repeats, with a second entry | kill after the entry |
| Provider fails, or both are out of quota | As any cloud call: its place is kept, no local attempt spent | failing stubs |
| Two outages; app restarted in one; notifications not allowed or paused | One notification each, none repeated; none at all, and no question from macOS | watcher test |
| The list cannot be read | "Couldn't read the list." with **Try Again**; the count line is left out | model test |
| Unknown word in the setting; older version | Waits | config test; the section written back by the old code path |

**Proof.** The marker test of the first version stays as it is and passes with the default. Two cases are added: with `cloud`
and sending open the marker arrives, exactly once, with a list entry; one minute earlier it does not. The chat, tool, agent,
image and host cases run again with sending open and must not find it.

**Before release.** Muse ran on our tasks on 64 GB only. No 48 GB Mac was found to test it on, so setup starts at 64 GB (D21).

## 6. Changes to what exists

1. **Settings section:** the Local model row gets **Set Up…**, or only the button when Ollama lists nothing; the menu shows
   names; a new menu row, an orange line, the "sent" line. With no model and the switch off, the status line says "Set up a
   local model to turn this on" or "Choose a local model to turn this on" instead of the server's trouble
   (`cmd/ai_local.go:156-159`).
2. **`ai local test`** gets `--model`, **`status --json`** new fields. Nothing is removed.
3. **Limits and timeouts:** none changed. New: 30 minutes, 1 minute, 2 minutes, 5 minutes without progress, 10 GB, and 10
   minutes in all for a cloud call of ticked data. A pressed button's cloud call has no limit otherwise
   (`internal/digest/timeout_generator.go:21-27`).
4. **Lock:** `ai-local.lock` is also held during a cloud call of ticked data.
   **Server check:** `internal/ollama` tells its results apart (section 3); today they are one error.
   **New texts:** "Local server gives no valid answer", "The local model is back. Try again.", "· work waits". The first
   replaces "Local server isn't running" where the connection was neither refused nor out of time (section 3), also where the
   menu says why it is empty (`cmd/ai_local.go:196-207`). Tests that stand in for a stopped server with any error have to use a refused connection (`cmd/ai_local_test.go:134`).
   **The list of reasons** gets three entries, because a call can now fail with them: "Local server is slow to answer" (until
   now a text of the status line only), "Local server gives no valid answer" and "The local model is back. Try again." The
   status line shows the command's text as it is, but the rest of the app recognises a waiting call by its own copy of the
   list (`CLIRunnerError.localWaitTexts`, `CLIRunner.swift:142`). Go's `reasonTexts` (`internal/localonly/wait.go`), the shared
   `internal/localonly/testdata/reason_texts.json` and the Swift list change in one commit; the tests on both sides that
   compare with the shared file (`wait_test.go:17`, `CLIRunnerTests.swift:390`) fail if one is forgotten. Without it a waiting
   recap would look failed and some screens would show a log line. "· work waits" is an ending of the status line, not a reason.
5. **Notifications:** one new kind under Account & System.
6. **Documents:** guide pages for settings, commands, privacy (with Ollama's cache, D15), providers and organization
   policy; `mdm-policy.md`, `files-outside-db.md` (three new files), `always-on-hub.md`, the feature note; the example
   profile. Comments and help texts that say "never goes to the cloud" (`cmd/ai_local.go:29`,
   `internal/localonly/select.go:1-5`, `wait.go:43-44`).

**LOCAL-01, today** (branch `lor-t18-docs`, not merged yet; two places change):

> There is no silent fallback: a missing server or model, a model that runs in the cloud, too small a context, battery
> power, an organization policy or settings that cannot be read never send the call to Claude or Codex.

**LOCAL-01, proposed:**

> There is no silent fallback: a model that runs in the cloud, too small a context, battery power, an organization policy
> or settings that cannot be read never send the call to Claude or Codex, and a missing server or model does so only under
> exception 7.

New in the list of exceptions:

> 7. The owner's choice to send. If the owner set "When the local model is unavailable" to **Send to Claude or Codex**, and
> the local server or the model has been missing for 30 minutes without a break, a call Watchtower makes itself (background
> work, a pressed button, an automation's `llm()`) goes to Claude or Codex with its raw text. Missing means that nothing
> listens at the address or that the server itself says it does not have the model. A model that the call itself has loaded does
> not count as missing when it is gone a moment later: the call waits. The default is to wait. Each such call is recorded
> before it is sent (time, kind of work, sources, provider, no text) and shown to the owner. Chats, agents, their tools,
> images and the always-on host have no such exception, and an organization can forbid it.

| Contract | Effect |
|---|---|
| LOCAL-01 | **Amended**, text above (D8). Its guard tests stay as they are, because the default is Wait |
| POLICY-01, POLICY-02 | Extended by the new key and its rows in the shared fixture |
| LOCAL-02 | Kept. The new commands get their decision in the guard list |
| LLMUSAGE-01 | Kept. The download joins the list of requests that are no model calls |
| BGAI-01, POLICY-03, READ-01, MEM-04, IDEA-01, FILES-01 | Kept |

If a guard test turns out to need a change, the plan stops and asks the owner.

## 7. Order of work

1. Setup: list, `models`, `pull`, `test --model`, then the window. 2. Muse on a 48 GB Mac (none was found, D21). 3. Sending: setting,
policy key, migration, counting, guard with the last check, the list. 4. Menu row, question, status, notification. 5. Guide and
contracts. Setup and sending do not depend on each other. The menu row ships only when step 3 is complete.
