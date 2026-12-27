# Commands and files in Chats

With Claude as your provider, the assistant in [Chats](ai-chat.md) can run a command, read or edit a file and fetch a web page, the way a coding session does. Each of these waits for your answer on a card unless you have said "always".

## Why use it

"Run the tests and tell me what failed" or "fix the typo in the README" takes one sentence. Reading files in the chat's own folder and editing its scratch folder need no card; a command, an edit or a read outside the chat's folder, a page fetch or a skill waits for your **Allow** or a rule you saved. Web search needs no card.

## How it works
<!-- learn
id: chat-permissions-card
title: Approve a chat's commands and edits
text: Before a chat runs a command, edits a file or fetches a page, a card asks: **Allow**, **Allow always** or **Deny**.
area: assistant
level: basics
kind: feature
since: 0.30.0
action: nav:chat
-->

Every chat works in a folder. A chat tied to a workbench works in that workbench's folder, so its edits show up in `git status` like a terminal session's. Any other chat gets its own scratch folder, which is deleted with the chat.

The assistant needs no card for searching the web, planning steps, reading files inside its folder and editing files in its own scratch folder. Everything else asks:

- **Run a command** (also a long command's output and stopping it) and **Fetch a web page**.
- **Edit a file** in a workbench folder, or anywhere outside the scratch folder.
- **Read outside this chat's folder**.
- **Use a skill**. The card warns that a skill can run its own allowed tools without asking again.

One command skips its card: the main chat's `watchtower browser` steps (open a page, read it, click) run at once. The sites come first, on their own card: see [Agent browser](workbench/agent-browser.md).

Chats also have a file sandbox. Your private folders (SSH and cloud keys, the `gh` and Docker logins) are blocked outright, and macOS never shows a stray permission prompt for Documents, Desktop or Downloads. The assistant's file tools can't read or edit the default locations of Watchtower's settings and data (`~/.config/watchtower`, `~/.local/share/watchtower`, `~/Library/Application Support/Watchtower`) or the assistants' logins (`~/.claude/.credentials*`, `~/.claude.json`, `~/.codex/auth.json`, the Keychains folder). Data you moved elsewhere isn't covered. If you approve a command that names one, the card marks it "touches Watchtower's or the assistant's credentials" and offers no **Allow always**.

## Using it
<!-- learn
id: chat-permissions-compound-always
title: Allow a command chain always
text: A chained command like `git status && git log` offers one **Allow always** that saves a rule for each program.
area: assistant
level: power
kind: tip
since: 0.32.0
action: nav:chat
-->

1. When the assistant needs a call approved, a card at the bottom of the reply names it in the assistant's own words, then shows the whole call, the folder it runs in and, for an edit, the change (**Show diff**). A long command shows three lines and **Show all ▸**.
2. **Allow** runs it once. **Deny** tells the assistant you said no. An unanswered card expires after 15 minutes.
3. **Allow always “…”** also saves a rule. Its label says what it covers: **Allow any “rg” command always**, **Allow always “git log”**, **Allow reads in ~/notes always**, **Allow edits in repo always**, **Allow example.com always**, **Allow skill “name” always**.
4. Manage rules in **Settings → Profile → Allowed without asking**. **Remove** makes the chat ask again from its next call.
5. On your iPhone the same card shows **Allow**, **Allow always** and **Deny**. Without the permission grant it says "Approve on the Mac". A call too long for the phone is answered on the Mac.
6. Once the reply ends, its answered cards fold into the reply's **Worked** list (**Worked · 9 steps · 5 actions**). Each is one line: what the call did and how it ended (for example **Allowed**, **Allowed always**, **Denied**, **Expired**, **Stopped**, **Failed**). Click a line to see the whole call; **Retry** or **Dismiss**, where they apply, sit there. A failed or interrupted call starts open.

A rule for a program trusts everything that program runs from the chat's folders. `make test` runs whatever the repository's Makefile says, and some programs run code through their own options. Every rule applies in every chat, not only the one where you pressed it. A command rule is not tied to a folder. A rule for an edit or a read covers one folder, from any chat. Add a rule only for programs and folders you trust. Edits to `.git`, `.claude` and similar folders always ask.

A command with several parts (`a && b`, `a; b`, `a || b`, a pipe) gets one **Allow always**, and its label names each program that has no rule yet (**Allow always “git log”, “grep”**); all of them are saved together. A leading `cd` into the chat's folder, `~/` paths and `2>/dev/null` are fine, but `&&` must follow that `cd` and later only `&&` or a pipe (`cd sub; git status` asks). After a pipe only simple filters such as `grep` or `head` are covered, so `ls | sort` always asks.

The card offers **Allow always** only when every part can get a rule.

A `curl` or `wget` rule covers one site (**Allow “curl” to example.com always**), including sending data to it and saving its reply to a file in the chat's folder. Only common options count: `curl -L` asks every time, and `wget` needs `--max-redirect=0` first and asks again once its file exists unless `-O` names it.

Commands that read files, such as `cat` and `grep`, can also look into folders where you already allowed reads. If such a folder is a git repository, `git` there runs under that repository's own settings, which can run programs, so allow reads only in repositories you trust.

Some commands never get **Allow always**: `rm`, `mv`, `cp`, `chmod`, `ln`, `tar`, `zip`, `unzip` and `rmdir`; a line where one part can change files and another has an argument (not a subcommand such as `status`, a leading `cd` folder or a `tail -5` count); programs that run code (`python`, `node`, `go run`); `cd` alone; and Watchtower's own command line. A web address with `?`, `&` or `#`, a `$(…)`, a redirect into a file (`> out.txt`; `2>/dev/null` is fine) and quoted `|`, `;` or `$` always ask, because the assistant cannot tell what such text will do.

Rules you saved earlier for `curl`, `wget`, `rm` and the others are removed, so those commands ask again. Reads never get a rule for `/`, a folder directly under `/`, your home folder, Documents, Desktop, Downloads or a folder holding credentials. Programs outside Watchtower's built-in list ask every time too.

The same card appears in the main chat, a target's chat, the automation editor, Inbox Tune and the idea, track, meeting, review and **Not clear?** chats. In the Inbox, a built-in call's row has **View full call** with the whole command or path.

## When it's empty or wrong

- **"Commands and file edits in chats need the Claude provider for now."** The footer shows this for Codex, OpenCode, Antigravity and GitHub Copilot. Codex, OpenCode, Antigravity, Copilot and Ollama chats lack the commands and edits that ask first; a Codex turn that reads a folder may run read-only commands without a card. Watchtower's tools work where the chat supports tools on that provider, and Quick Connections with Claude and Codex (the automation editor's chat is unavailable on Ollama (use Form or Script, or switch to Claude, Codex, OpenCode, Antigravity or GitHub Copilot), and Inbox Tune needs one of those five), except when Codex, OpenCode, Antigravity or GitHub Copilot reads a folder: write tools and Quick Connections are then off.
- **"Commands and file access are off: the file sandbox is unavailable."** The chat's first reply says so when macOS's sandbox tool is missing. The assistant keeps its Watchtower tools and tool search.
- **A card says "Expired — no answer in 15 min".** Nothing ran. The assistant asks again if it still needs the call.
- **A card says "Allowed once — the rule was not saved".** The call was allowed once, but saving the rule failed. Read the result in the chat to see whether it ran. Press **Allow always** on the next card, or check **Settings → Profile → Allowed without asking**.
- **A helper's late request gets no card.** A background helper the assistant started can ask after its turn has ended. That request is denied.

## Related

- [Chats](ai-chat.md)
- [Writing and changing things from Chats](ai-chat-actions.md)
- [Quick Connections](quick-connections.md)

For developers: docs/features/chat-workbench-parity.md
