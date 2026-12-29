# AI providers, models and cost

Watchtower has no AI of its own and no API key to paste. It calls a provider you already use, and every AI feature goes through the one you pick in **Settings → System → AI**. This page covers the choices, what costs what, and where to watch usage.

## The providers
<!-- learn
id: ai-pick-provider-antigravity
title: Pick the AI provider you already use
text: Choose Claude, Codex, OpenCode, GitHub Copilot, Antigravity or a local model in **Settings → System → AI**.
replaces: [ai-pick-any-provider]
changed: Antigravity can now run Watchtower's AI.
area: setup
level: next
kind: feature
since: 0.37.0
-->

| Provider | How it runs | Needs |
|---|---|---|
| **Claude** (default) | The Claude Code command-line tool | Installed and signed in |
| **Codex** | The Codex command-line tool | Installed and signed in |
| **Ollama / Local** | Any OpenAI-compatible server (Ollama, LM Studio, vLLM), at `http://localhost:11434` unless you change it | A running server and a chosen model |
| **OpenCode** | The OpenCode command-line tool, version 2 (`opencode`) | Installed and signed in to a provider in OpenCode |
| **GitHub Copilot** | The GitHub Copilot command-line tool (`copilot`) | Installed and signed in |
| **Antigravity** | The Antigravity command-line tool (`agy`) | Installed and signed in |

OpenCode sends the text to the AI provider you signed in to in OpenCode. It runs the background features and Watchtower's tools and reads images. It reads a project folder in the chats and reviews about code, with [some limits](#what-opencode-and-github-copilot-read-in-a-folder). It has no PDF reading, web search, commands and file edits, Quick Connections, reserve provider or plan limits in Watchtower. It can also use [a provider from your own `opencode.json`](#use-a-provider-from-your-opencodejson). An automation's `agent()` step gets no provider key from the environment: sign in with `opencode auth login`, or keep the key in a file (below). An `llm()` step works like any other AI call of Watchtower.

GitHub Copilot runs every background feature, Watchtower's tools and images. It also reads a project folder in the chats and reviews about code, with the same limits. It has no PDF reading, web search, commands and file edits, Quick Connections, reserve provider or plan limits in Watchtower.

Antigravity does the same as GitHub Copilot here, and reads a project folder with the same limits. Unlike GitHub Copilot, it shows its [plan limits](../features/plans.md).

Setup checks the Claude, Codex, OpenCode, Antigravity or Copilot tool and keeps **Continue** off until it finds one ([Set up Watchtower](../start/setup.md)). When no provider is picked and only Codex is installed, setup picks Codex for you. If Watchtower cannot find the tool, set its path under **Settings → System → AI** (the field shows "Auto-detect"), then press **Test connection**. The main chat also has a provider and model pill for switching per chat. If your company's profile limits providers, the provider picker in **Settings → System → AI** lists only those; a configured provider it forbids shows "(not allowed)" there, and every AI call fails until you pick another.

### What OpenCode and GitHub Copilot read in a folder
<!-- learn
id: ai-folder-opencode-copilot
title: Ask about code on OpenCode or Copilot
text: Select code in **Files** and press ⌘I: the assistant reads the workbench folder, with either provider.
area: development
level: power
kind: feature
since: 0.36.0
action: nav:projects
-->

With OpenCode, Antigravity or GitHub Copilot, the assistant can read the folder in a question about code, **Not clear?**, **Discuss**, spec review and the **Reviewer** of **Branch review**. It only reads. All of this section holds for Antigravity too.

In these chats it has no tools that write or send, such as creating a target or a Slack message, and no Quick Connections. Ollama reads no folder.

- **What it sees.** Text files of the folder itself, up to 5 MB each. Files git ignores and build folders such as `node_modules` are not shown. A `.env` file that git does not ignore is read like any other file.
- **Credential files.** Watchtower leaves out your account's credential files, such as those in `~/.ssh`, and the sign-in files of Claude Code, Codex, Copilot, Gemini and OpenCode, when it recognizes them. It can miss one that `~/.ssh` or a similar folder only links to, and one in an agent's folder that you moved. It does not recognize a key you wrote into another settings file yourself.
- **A repository inside the folder.** Files of a submodule or of another repository inside the folder are neither listed nor read. This is also so when the folder itself is no repository: in a folder that holds several repositories the assistant sees only what is not inside one of them. Bind the workbench to the repository you ask about.
- **Letter case.** If the workbench is on a folder inside a repository and its name differs from the one git recorded only in capital letters (`src` on disk, `Src` in git), files git already tracks are missing. Give the folder the name git recorded.

### Use a provider from your opencode.json
<!-- learn
id: ai-opencode-own-provider
title: Use your own OpenCode provider
text: Write a provider's key in `opencode.json` as `{env:NAME}` or `{file:path}`, and Watchtower's AI calls use it too.
area: setup
level: power
kind: tip
since: 0.36.0
-->

Watchtower's AI calls through OpenCode can use a provider, such as your company's gateway, that you defined in OpenCode's global config folder (`~/.config/opencode`, `opencode.json` or `opencode.jsonc`). Watchtower copies the definition without the key, so write the key as a reference:

- `"apiKey": "{file:~/.secrets/acme-key}"` works everywhere.
- `"apiKey": "{env:ACME_KEY}"` works only when Watchtower itself has the variable. It does not read your shell profile.

Then type the model as `provider/model` in **Settings → System → AI**. A change in the file counts from the next call.

A provider is refused, and the error names it and says why, when:

- a key is written as plain text (a placeholder such as `none` counts too);
- another option or header has plain text that Watchtower does not know to be harmless, even when it is not a key;
- the address has a user name, a `?` part or something that looks like a key;
- its package is not one that OpenCode documents (`@ai-sdk/…`, `@opencode/ai/…`);
- the variable is not set, or the key's file is not there;
- the reference points to the sign-in of another program (another agent, `gh`, AWS, OpenCode's own `auth.json`), `~/.ssh` or Watchtower's own files.

For plain text there are two ways out: write the value as a reference, or remove the field. The rule is strict on purpose: a provider with one unknown harmless option is refused rather than copied with a possible key. `whitelist` and `blacklist` are kept, so a model you blocked stays blocked.

If the file itself is broken, no AI call through OpenCode starts until you fix it. A project's `opencode.json`, and the tools, MCP servers, plugins, agents and default model of yours, are never used here.

## Light and strong models
<!-- learn
id: ai-models-per-provider
title: Keep models for each provider
text: Set **Light model** and **Strong model** in **Settings → System → AI**; each provider keeps its choices.
replaces: [ai-own-models]
changed: Switching providers restores their saved models.
area: setup
level: power
kind: tip
since: 0.26.5
-->

Every AI call is routed to one of two tiers, and each provider has a model per tier.

- **Light** is the cheap, fast tier for bounded jobs: channel digest batches, rollups, people batches, memory extraction, mail and Jira digests, reaction commands and chat titles.
- **Strong** is for work where quality matters: briefings, day plans, recaps, tracks, idea consolidation and the chat.

Defaults:

- **Claude:** the aliases `haiku` (light) and `opus` (strong), which move to the newest model of each class without a Watchtower update.
- **Codex:** `gpt-5.6-luna` (light) and `gpt-5.6-sol` (strong), the models the Codex tool offers on a ChatGPT sign-in. A newer model such as `gpt-6-astra` needs an up-to-date Codex: run `codex update`, then type it into **Strong model**.
- **Ollama / Local:** none, so pick a model; one model then serves both tiers.
- **OpenCode:** none. While a tier is empty, OpenCode picks a model of a provider you signed in to or defined; Watchtower does not read the default in your own `opencode.json`. To choose one, type it as `provider/model`. OpenCode's own free models work only when you type one.
- **Antigravity:** none. `agy` picks the model; to choose one, type its name.
- **GitHub Copilot:** `auto` for both tiers, so Copilot picks the model. To choose one, type its name.

Override either tier in **Light model** and **Strong model**, or press **Provider default** to clear it.

Each provider keeps its own model choices. Switching providers restores its saved choices; a provider without saved choices starts with **Provider default**.

## A reserve provider for quota limits
<!-- learn
id: ai-reserve-provider-settings
title: Keep working when your AI plan runs out
text: Turn on **Use reserve when limits are reached** in **Settings → System → AI** to switch to Codex or Claude.
replaces: [ai-reserve-provider]
changed: The reserve is set up in Settings now, and chats and automations can use it too.
area: setup
level: power
kind: tip
since: 0.27.0
action: hotkey:settings
-->

If you have both Claude Code and Codex, the other one can stand in when your plan's quota runs out. In **Settings → System → AI**, choose your **Preferred provider**, check the other provider's models and CLI path under **Reserve provider**, then turn on **Use reserve when limits are reached** and save. The switch starts off; installing or testing the other CLI never turns it on.

**Check connection** checks the installed CLI without sending an AI prompt. **Not verified** means sign-in cannot safely be confirmed from metadata; **Test connection** sends one short request with that provider's strong model and account, possibly using paid quota. With **OpenCode** and no **Strong model**, it tests the model OpenCode picks and names it. It tests your unsaved model and path without testing the light model or switching to the reserve.

**Saved provider limits → Check again** only reads local quota metadata and is limited to once a minute. A reset time passing does not prove recovery; a waiting safe request must succeed. Saving shows **Applying provider settings** until the background service confirms the saved configuration; it takes the change without a restart, and tasks already running and Workbench sessions carry on; **Retry** after an apply failure checks the latest saved settings.

You can also enable the reserve in Terminal:

```
watchtower config set ai.fallback.provider codex
watchtower config set ai.fallback.enabled true
```

Use `claude` as the provider when Codex is your main one. Background summaries and your automations' AI steps switch only on a confirmed quota error, with the reserve's own **Light model** and **Strong model**. When both are out of quota, supported unfinished AI steps wait for a later sync; source syncing continues. A provider your company's profile forbids is never used as the reserve. Workbench sessions keep their own agent.

New chats use **Preferred + reserve · Auto**. **Only** with a provider's name (such as **Only Claude** or **Only GitHub Copilot**) or an explicit model pins the chat; old chats keep their pins until you explicitly choose **Preferred + reserve · Auto model**. **Current provider** shows who actually answers and its model. Codex reads the images you attach to a message, with that message only (attach one again to ask about it later), but not PDFs or a project's images and PDFs; Ollama reads none of them, so with Ollama the paperclip picks text files only and a line under the chat says what it can't do. They start fresh on every reply and re-read the text files you sent earlier, newest first, up to 256 KB; an older file past that is named instead of read, so attach it again. A reserve missing a required tool or attachment is refused before startup.

The reserve is chosen before a new turn starts. A quota failure after work starts keeps the partial reply and offers **Review actions**, which opens saved actions without sending, approving or repeating anything. Check those actions, choose a provider if needed, then send a new message.

A healthy reserve stays with the chat after the preferred provider recovers. **Use Claude** or **Use Codex** switches back between turns and keeps your draft. If that reserve later reaches its own limit, the next new turn can use the recovered compatible preferred provider. **Claude can be tried** or **Codex can be tried** means no local quota block is currently recorded. It does not prove a background task completed or that the provider will accept the next request. Availability refreshes when you enter a chat, return to the app or finish a turn; the app never sends a paid test prompt just to check recovery.

An automatic chat moves to the reserve at a quota limit even when it was offered claude.ai tools, which only Claude supplies. The chat then shows **claude.ai tools are unavailable with Codex. This chat continues without them.**, and the line stays while the chat uses that reserve, including after you reopen it. Switch back with **Use Claude** between turns to get the tools again. A started turn or a custom automation run is never repeated on the reserve; required attachments, explicit pins and your organization's policy still apply.

To stop using the reserve, turn off **Use reserve when limits are reached** and save. Without it, chats never move to another provider. Future jobs use the preferred provider and active work finishes with its current settings; your model settings, chats, pending source data, usage and sign-ins stay in place.

If you change the preferred provider later, the saved reserve may no longer pair with it. Settings then shows **Reserve … no longer pairs with the preferred provider, so automatic switching is off.** Press **Clear** and save, or pick another reserve. Other settings still save while this warning shows.
## Keep Slack, mail or meetings on this Mac
<!-- learn
id: ai-on-this-mac-only
title: Keep raw messages on this Mac
text: Tick Slack, Email or Meetings in **On This Mac Only**: a local model reads their raw text, not Claude or Codex.
area: setup
level: power
kind: feature
since: 0.36.0
action: hotkey:settings
-->

You can use Claude or Codex and still keep some sources away from them. In **Settings → System → AI → On This Mac Only**, tick **Slack**, **Email** or **Meetings**: AI work that reads their raw text then runs on a model on this Mac. [Privacy](privacy.md#keep-raw-text-on-this-mac) says what this protects and what it does not.

1. Get a local model: press **Set Up Local Model…** and follow [the three steps](#set-up-a-local-model). If you already have one in [Ollama](https://ollama.com), choose it in **Local model**.
2. Turn on **Process selected data on this Mac only**, then tick the sources. Changes here apply at once, without **Save**. If you chose the model yourself, press **Test** now: the button works only while the switch is on.
3. Decide on **Run on battery power**. With it off, the work waits until the Mac is plugged in.
4. Decide what happens [when the local model is unavailable](#when-the-local-model-is-unavailable). Out of the box the work waits.

**What runs locally.** Everything that can see the ticked text: digests, tracks, people cards, memory, mail digests and recaps, and also the briefing, Catch Up, meeting prep, ideas, reaction commands and `llm()` steps of automations. A local model is slower and can miss more. It does one thing at a time, and a button you press goes before background work.

**When the model fails on something.** After three tries Watchtower passes that one mail thread, stretch of a channel or idea source, so it will be missing from digests, memory or ideas. **N items skipped this week** counts them. Memory reads a very long mail thread without its oldest part.

**What stops.** Images from ticked sources get no description, and `watchtower ask` refuses while anything is ticked; ask in the chat instead. In chats, answers a local model gave earlier are not sent to Claude or Codex.

**Turning it off.** If work is waiting, Watchtower asks first: **Waiting work will go to Claude or Codex.** Choose **Turn Off** or **Cancel**.

**When something is wrong.** **Server or model isn't on this Mac** means the address points to another machine, or Ollama runs that model in the cloud. **The local model couldn't be loaded** means Ollama answers and has the model but cannot start it, often for lack of memory: choose a smaller model or quit other apps. **Watchtower can't open the local model's lock file** means Watchtower cannot write in its own folder in your home folder. **Watchtower's settings can't be read** means the settings file is damaged: until you repair it as the line says, all three sources stay on this Mac. **Local server gives no valid answer** often means that another program, not Ollama, answers at the address: LM Studio and other local servers do not work for this.

### Set up a local model
<!-- learn
id: ai-set-up-local-model
title: Set up a local model in three steps
text: **Set Up Local Model…** in Settings opens Ollama, downloads a model that passed our tests and tries it.
area: setup
level: power
kind: feature
since: 0.37.0
action: hotkey:settings
-->

In **Settings → System → AI → On This Mac Only**, press **Set Up Local Model…** (**Set Up…** once you have a model). It has three steps:

1. **Ollama.** If it is not running, press **Open Ollama**. If it is not installed, **Open ollama.com** takes you to its download page; you install it yourself.
2. **The model.** Choose one and press **Download … GB**, or **Use This Model** if Ollama already has it. **Recommended** marks the one we suggest for this Mac.
3. **The test.** The model answers a short made-up question. If the test passes, this is your **Local model**. If not, your settings stay as they were.

Setup does not turn On This Mac Only on: do that and tick the sources afterwards.

| Model | Download | Mac memory | In our tests |
|---|---|---|---|
| Muse Glimmer 1.5 | 19 GB | 64 GB or more | The most accurate, slower |
| Qwen 4 35B | 36 GB | 64 GB or more | The fastest, sometimes puts Chinese characters into answers |

Keep 10 GB of disk free on top of the download. With less memory setup offers no model: the smaller ones we tried missed too much. You can still add one in Ollama yourself and choose it under **Local model**. It must handle at least 32,000 tokens of context.

You can close the window while the model downloads; the settings show the progress, and the download goes on while Watchtower is open. After the Mac sleeps it goes on by itself if the internet is back within 5 minutes. If it failed, press **Show**, then **Try Again**. If it stopped, for example because you quit Watchtower, press **Show**, then **Continue**: it goes on where it was, also if Ollama was restarted.

If the test says that the context is too small, move the context length in Ollama's settings to 32k or more and try again.

### When the local model is unavailable
<!-- learn
id: ai-local-model-unavailable
title: Choose what happens without the model
text: **When the local model is unavailable**: let the work wait, or allow Claude or Codex to do it after 30 minutes.
area: setup
level: power
kind: feature
since: 0.37.0
action: hotkey:settings
-->

The menu **When the local model is unavailable** in **On This Mac Only** has two choices.

**Wait** is the default. The work waits and starts by itself later. The line in the section says why, for example **Local server isn't running** or **Waiting for power**, and since when. Two things do not wait: something you started yourself fails at once and tells you the reason, and so does a run of your own automation, which is not repeated.

**Send to Claude or Codex** lets raw text of the ticked sources leave this Mac when the local model has been missing for 30 minutes. Watchtower asks **Let ticked data leave this Mac?** first. Work that is already waiting goes too, and what was sent can't be taken back. It uses your Claude or Codex plan like any other AI work: after a long wait the waiting work can use up a noticeable part of your plan's limit. Choosing **Wait** stops it.

- **What counts as missing.** Ollama is not running, or the model is not in it. For any other reason, such as battery power, a slow answer or too small a context, the work goes on waiting.
- **When the 30 minutes start.** When Watchtower first finds the model missing. They start again if the model comes back, the Mac sleeps, Watchtower restarts, or you change something in this section.
- **What is sent.** AI work of Watchtower itself: background work, buttons you press, and `llm()` steps of your automations. Chats and agents still do not get the raw text, and images are not sent.
- **Paused background AI** sends nothing in the background, but a button you press may still send. **Pause Sync** does not stop the 30 minutes, and a button may send then too.
- **How you notice.** A notification says that the text is going to Claude or Codex, once each time the model goes missing. A notification that was off or paused at that moment does not come later. While sending is allowed, an orange line names the sources that can leave, and while the model is missing the state line says from when work goes to Claude or Codex, or since when it can.
- **What was sent.** The section shows **N items sent to Claude or Codex this week**. An item is one AI call, which can hold many messages. **Show** beside it lists the calls of the last 30 days with the time and the kind of work, not the text. The line goes away after a week without sending; `watchtower ai local sent` still shows the list.
- **When you can't choose it.** It needs a ticked source, and Claude or Codex as your AI provider. Your organization can lock the menu on **Wait**. An [always-on host](../start/always-on-host.md) always waits.

To stop it, choose **Wait**: from the next call on, nothing more is sent.

## What drives cost
<!-- learn
id: ai-mute-channel
title: Mute a noisy channel for AI
text: In **Statistics**, **Mute for AI** keeps a bot-heavy channel or person out of digests, tracks and the briefing.
area: setup
level: next
kind: tip
since: 0.24.0
action: nav:statistics
-->

- **Features, not tabs.** Slack Digests and Tracks are the heavy ones, every cycle. People Cards, Stream Digests, Ideas, Memory, Next Step and Knowledge search (its images) are medium. Briefing and Day Plan are light, once a day. Attention detection and subscription plan limits spend nothing. The badge is in **Settings → Features** ([Turning features on and off](features-on-and-off.md)).
- **Channels.** Digests are per channel, so a bot-heavy channel burns tokens. In **Statistics** you can **Mute for AI** a channel or a person; muted ones are skipped by digests, tracks and the briefing, but the chat, Catch Up and Memory can still read them.
- **Chat and Workbench.** They cost nothing until you send a message or start a session. One exception: in [Branch review](../features/workbench/diff-review.md), **Deep** mode makes a strong-model AI overview when a round opens and after each **Refresh** that finds new changes; **Quick** mode makes one only when you press **Make overview**.
- **A fresh connection.** The first month of history is processed by AI too. See [History backfill](history-backfill.md).
- **Parallelism.** **Settings → System → AI → Workers** (default 5; the **Workers** field under Sync is separate and not about AI) caps parallel AI calls.

On a local Ollama model nothing is billed, but speed and quality depend on the model you run.

## Where to see usage
<!-- learn
id: ai-usage-ledger
title: See what Watchtower spends on AI
text: Open **Usage → Watchtower** to see each AI job's calls, tokens and cost, so you know what to switch off.
area: setup
level: basics
kind: feature
since: 0.26.3
action: nav:usage
replaces: [ai-usage-by-day]
changed: Usage now shows every AI call by job, with cost, on the Watchtower tab.
-->

**Usage** has four tabs:

- **Plans**: Claude, Codex and Antigravity subscription limits, history and forecasts ([Plans and subscription limits](../features/plans.md)).
- **Watchtower**: what Watchtower, your automations and your chats spend on AI, for **Today**, **7 days** or **30 days**. A totals row shows calls, fresh input, cache, output and cost for Watchtower, your automations and chats together, the same total Home shows; workbenches are not in it. Below it, **Watchtower collecting and processing** lists each job (digests, briefing, ideas, memory, images, built-in automations and so on) with calls, tokens, output, cost and tokens per call, and its own tokens and cost next to the title. **Your automations** is a separate section with one row per automation of your own. Tokens everywhere on the tab count fresh input, cache and output together, so the rows add up to their section's title. **Chats and workbenches** shows one line each: your chats, and workbench sessions plus the helper calls Watchtower makes for workbenches. Workbench sessions count only for workbenches with analytics on; the tab names the ones left out.
- **Progress**: history of the background runs and their steps, without tokens.
- **Usage**: pick a day to see its run log, one entry per background run with status, duration, items and errors. It shows no tokens or money; **Open Watchtower tab** takes you there.

Reading the numbers:

- Cost is what the provider reports, which for Claude is the price at API rates even on a subscription, so it is not your bill. A figure with **≈** is an estimate from a price table, and **≥** means some calls have no price (Codex, Antigravity, GitHub Copilot and local models), so the real total is higher; those calls still count in the token columns.
- A grey line under the totals names every gap in them: calls where the provider gave no usage (counted by length), calls with no price, and **Untagged** calls, which a Watchtower job lists with the command that made it.
- The tab starts counting from the first AI call after the update ("Recording starts with the next AI call"), keeps 90 days and refreshes every minute. Home shows today's total as **AI spend** (Watchtower, your automations and chats, without workbenches).
- A call that could not be written anywhere is missing from the tab; the cause (usually a full disk) leaves a line in `watchtower.log`.

For a terminal, `watchtower usage llm` prints the same numbers ([Command-line reference](../reference/cli.md)).

## Claude plan limits
<!-- learn: none -->

**Usage → Plans** shows Claude, Codex and Antigravity subscription limits separately, with history, forecasts and independent refresh. Claude's limits belong to the account, so chats and Claude Code draw from the same windows.

All three readers use existing sign-ins without AI model calls. The common **Subscription plan limits** feature switches them off together. Claude's limit notices have their own switch, the **Plan limits** row in [Notifications](../features/notifications.md); Codex and Antigravity send no notices and only add information to Plans and the menu.

See [Plans and subscription limits](../features/plans.md) for window selection, menu counters, stale data and sign-in fixes.

## Related

- [How Watchtower works](how-watchtower-works.md)
- [Privacy](privacy.md): what is sent to the provider.
- [Troubleshooting](../troubleshooting/README.md)

For developers: [docs/features/llm-usage-ledger.md](../../features/llm-usage-ledger.md), [docs/features/model-provider-registry.md](../../features/model-provider-registry.md), [docs/features/claude-plan-limits.md](../../features/claude-plan-limits.md)
