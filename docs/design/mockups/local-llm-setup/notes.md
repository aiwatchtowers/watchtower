# Local model setup and the "unavailable" choice: notes for the spec

Mockup: `index.html` (`#dark` for dark), shots beside it. Extends the spec of 2026-12-24 (its D6). Owner's decision: ask #1380.
*Proposal* = not decided yet. **Since 2026-12-25 the spec `docs/superpowers/specs/2026-12-25-local-llm-setup-design.md` decides;
where these notes differ, it wins.** Out since the test of 2026-12-25: the two small models (setup starts at 64 GB, because no 48 GB Mac was found to test Muse on) and the
named copy; what is said about them below is history. Added with the spec: new states, and the names of work in the list as the Usage screen has them.
The shots `models-*.png`, `download-*.png` and `unavailable-*.png` were drawn before the changes of 2026-12-26 (64 GB, two texts); `index.html` is newer.

## 1. Setup

**Set Up Local Model…** in the Local model row opens a sheet: **1** Ollama, **2** model and download, **3** test. Finished steps
are skipped. The model is saved only after the test passes. Setup never turns on the main switch or a tick.

| State | How it is known | Button | If that fails |
|---|---|---|---|
| Ollama not found | no answer, macOS knows no Ollama app | Open ollama.com | keeps looking |
| Installed, not running | no answer, app known | Open Ollama | after 30 s: Try Again |
| Address of another computer | not loopback; **no request is sent** | Use This Mac | refused as today |
| Another program answers | not Ollama's answer | Check Again | stays |
| Ollama too old | `/api/version` | Open ollama.com, Choose Another Model | keeps looking |
| Too little memory | model's minimum | row is off | – |
| Disk too small | free < download + 10 GB (*proposal*) | Check Again | another model |
| Already installed | Ollama's list | Use This Model | goes to the test |
| Downloading | `/api/pull` progress | Close, Cancel Download | rows below |
| Watchtower was closed | app remembers model and progress | Continue | goes on where it was |
| No internet, other failure | Ollama's error | Try Again, Choose Another Model | Ollama's words shown |
| Test failed | today's Test, up to 5 min | Try Again, Choose Another Model | nothing saved |
| Organization's policy | today's check, again before download and save | Close | locked as today |

- Closing the sheet keeps the download; quitting the app stops it. Ollama resumes a cancelled download, and after a restart it goes on where it was (checked with Ollama 0.40.26).
- No macOS prompts: other computers are never called, and only the home disk is checked. If Ollama keeps models on another disk, the owner downloads there and uses the menu.
- **Context trap.** Ollama picks the context by graphics memory: 4k below 24 GiB, 32k up to 48 [1]. We need 32,000, so Macs with up to about 32 GB
  would fail right after the download, and our call API cannot set it [2]. *Proposal:* make a named copy in Ollama with a fixed context
  (32,768; 65,536 from 48 GB). **Verify first** that this works in both Ollama engines, uses no second set of files, and fits in memory. Otherwise: point to the slider in Ollama's settings.

## 2. Models

The list is a JSON file built into the Go binary and changes with app releases; nothing is fetched. Preselected: the first model whose
*comfortable* memory fits this Mac. A model outside the list is not offered for download; once in Ollama it is in the menu, with the same checks.

| Model (Ollama tag) | Download | Memory: min / comfortable | Max context | Our tests |
|---|---|---|---|---|
| `muse-glimmer-1.5:30b` [3] | 19 GB | 64 / 64 GB | 1M | 64 GB: most accurate, slower. Ollama 0.40.25+ [7] |
| `qwen4:35b-a3b-nvfp4` [4] | 36 GB | 64 / 64 GB | 1M | 64 GB: fastest, sometimes Chinese characters. Ollama 0.40.21+ [7] |
| `gemma4:12b` [5] | 8 GB | 16 / 24 GB | 256K | **untested** |
| `qwen3.5:9b` [6] | 7 GB | 16 / – | 256K | **untested** |

All four are Apache 2.0. Memory figures are our estimates, except that Muse's publisher says it runs on a 32 GB Mac [3].

| This Mac | Preselected |
|---|---|
| 16 GB | none; the two small ones with a warning, **untested** |
| 24, 32 GB | Gemma 4 12B, "Fits this Mac", **untested**; on 32 GB also Muse, "Tight on this Mac", **untested** there |
| 48 GB | none: no such Mac was found to test Muse on |
| 64 GB and more | Muse; Qwen 4 as the fast choice. Tested on 64 GB only |

- Ollama enforces reply schemas in the local server and publishes no per-model list [8]. Test both small models with our schemas, in the owner's languages, before release.
- The fix for Qwen 4's Chinese characters is a third-party change to the weights; we do not ship it.

Read 2026-12-25: [1] docs.ollama.com/context-length · [2] docs.ollama.com/api/openai-compatibility · ollama.com/library/: [3] muse-glimmer-1.5, [4] qwen4,
[5] gemma4, [6] qwen3.5 · [7] github.com/ollama/ollama/releases · [8] docs.ollama.com/capabilities/structured-outputs

## 3. When the local model is unavailable

A menu under Run on battery power: **Wait** (default) or **Send to Claude or Codex**. The second asks first, then keeps an orange line naming the
ticked sources. Going back needs no question. *Proposal:* the cloud is used only after the server or model has been **missing for 30 minutes
without a break**, awake time only, counted anew after wake or login; otherwise every login would send data before Ollama starts.

| What happened | Cloud? | Why |
|---|---|---|
| Server doesn't answer; model not installed | **after 30 min** | there is no local model at all |
| On battery | no | a planned pause with its own switch |
| Context too small; server or model not on this Mac | no | a wrong setting, fixed on screen |
| Busy or slow | no | the model works |
| Text too long, timeout on one item, bad answer | no | would leak piece by piece while the status says Ready; skipped and counted as today |
| Images | no | no local model takes them, so it would be permanent |
| Organization forbids local AI | no | a policy must not cause sending; the owner can untick |
| Settings unreadable | **never** | the permission itself cannot be read |

- **Decided** in the Go guard, per call; a missing or unknown value means Wait. The cloud's own policy, consent and quota rules still apply. Pressed buttons follow the same rule.
- **Seen afterwards:** status line with the time; "N items sent to Claude or Codex this week" with a list (time, work, sources, provider, no text, 30 days); one
  notification when sending starts, if notifications are already allowed. Needs a record of sent calls and of "missing since".
- **Chats and agents' tools:** no change, still no raw text. **Automations:** `llm()` follows the setting; `agent()` and `session()` after a raw read stay refused.
- **Always-on host:** always waits; the choice does not travel there. The host needs the same named copy of the model, made by a command.
- **Contract,** proposed: "Raw text of a ticked source never goes to a cloud model, unless the owner chose Send to Claude or Codex and the local server or
  model has been missing for 30 minutes. Chats, agents, images and the always-on host have no such exception."

## 4. For the owner

1. A fixed 30-minute delay. Recommended: yes.
2. Only a missing server or model opens the cloud; battery does not. Recommended: yes.
3. The new contract sentence. Recommended: yes; needed before code for section 3.
4. Untested models for 16–32 GB. Recommended: ship them labelled, after the schema and language test; otherwise start at 48 GB.
5. Preselected on 64 GB. Recommended: Muse (accurate), not Qwen 4 (fast).
6. The always-on host always waits. Recommended: yes.
