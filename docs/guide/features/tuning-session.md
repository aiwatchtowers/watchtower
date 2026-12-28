# Tuning session

**Tune** in a workbench's **Analytics** starts an agent session that looks at your LLM setup with the numbers in front of it: Watchtower's prompts, your Claude Code, Codex, OpenCode and Copilot skills, instruction files and allow rules. It is for the person who wants to know why something costs or fails and get the edit that fixes it. Edits it files for Watchtower to measure change nothing until you press **Accept**.

## Why use it
<!-- learn
id: tuning-session-open
replaces: [tuning-chat-open]
title: Tune prompts and skills in a session
text: Press **Tune** in a workbench's Analytics to start a session that reads your numbers and files edits you accept.
area: development
level: power
kind: feature
since: 0.29.8
action: nav:projects
-->

The Analytics numbers tell you that cost per task grew or that a skill never runs, but not what to change. The tuning session reads the report, the sessions and the files behind them, and answers with one concrete edit. You keep it only if it works: an accepted edit gets the [agent coach](agent-coach.md)'s 14-day verdict and can be rolled back.

## How it works

Tune starts a real workbench session called **Tuning**, in the workbench's main folder, with your default agent from Settings → System → Workbench → Default Agent (Claude Code, Codex, OpenCode, Antigravity or GitHub Copilot). Like any session, it has your shell, files, plugins, permission prompts and the Watchtower tools. Analytics stays left, the chat right.

Its tuning tools read this workbench's agent report and sessions, Watchtower's AI spending and prompts, your skills, instruction files and allow rules, and the coach's proposals. They read no Slack, mail, Jira, Linear or meeting text.

When the session files a proposal, the coach's card appears in the pane's **Proposed edits**. A proposal edits one place:

- extra lines for a Watchtower prompt, or for a Watchtower skill (added under **Owner additions (approved by the owner)**, so skill updates still reach you);
- one of your skills in `~/.claude/skills` or, for Codex, `~/.agents/skills` or `~/.codex/skills`, or, for OpenCode, `~/.config/opencode/skills`, or, for Copilot, `~/.copilot/skills`. The skill must already exist;
- `~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`, `~/.gemini/GEMINI.md` for Antigravity, your instructions and target procedure, or the allow rules of Claude Code or Codex (`~/.codex/rules/default.rules`, read-only commands and tests only);
- a file in the workbench folder itself (next section).

Proposals from the session do not count toward the weekly pass's three open suggestions, and one text has only one open proposal at a time.

The session can also edit files directly with its own shell, as any session can, under your permission settings. Watchtower does not measure or roll back such an edit, and the session is told to say so before it makes one.

### Edits to the workbench folder's own files

A proposal can also edit five files in the workbench's own folder, never in a session's worktree: `CLAUDE.md`, `AGENTS.md`, `.claude/skills/<name>/SKILL.md`, `.agents/skills/<name>/SKILL.md` and `.watchtower/workflow.md`. Only `CLAUDE.md` and `AGENTS.md` may be created; the others must exist.

If the folder's `origin` is on github.com, or on another host where `gh` is logged in (GitHub Enterprise), **Accept** opens a pull request with the one file against the default branch and leaves your working copy and branches alone. You review and merge it on GitHub, then pull the default branch into the workbench folder: sessions start from that checkout, so they get the edit only after the pull. The card links the PR, and the 14-day verdict starts at the merge, so pull soon after merging or the first days measure sessions without the edit. A GitHub folder needs the GitHub CLI logged in (`gh auth login`); without it **Accept** is refused, never silently written to your working copy.

For any other folder (no `origin`, or an ssh host alias that is not github.com), **Accept** writes the file and nothing else: Watchtower runs no git command that changes anything, so you review the change and commit it yourself. The 14-day verdict starts once the commit is seen.

## Using it

1. Open a workbench's **Analytics** (analytics must be on) and press **Tune** in the header. The panel opens on the right and the session starts; drag the panel's edge to resize it, and press **Esc** or **Tune** again to close it.
2. Ask your question in the chat, such as "Why did cost per task grow?" or "Which skills never run?". The brief carries the period and agent filter the pane showed when the session started, a snapshot: name another period in the chat, or press **New Tuning Session**.
3. On a proposal card in **Proposed edits**, **Accept** applies it, **Edit…** lets you change the text first (not for Claude Code allow rules), and **Decline** closes it for good. The list updates when the session files a proposal; if the panel was closed, it updates within a minute. An accepted edit moves to **Accepted edits**, where **Roll Back** lives.
4. **Open in Terminal** shows the same session in a terminal. **New Tuning Session** starts a fresh one; the old one stays in the workbench's session list.

Press **Tune** again later and you get the same session back, resumed if it stopped. A session you finished or deleted is replaced by a new one. If the session asks you something, the question opens in a drawer over the Analytics pane.

For a workbench file in a GitHub folder the **Accepted edits** row reads **Waiting for the merge** next to the PR link, then **measuring · verdict on** a date once merged. Rolling it back closes the PR if it is open, or opens a revert PR if it merged; merge that to remove the edit. If the file changed on the default branch since the merge, the roll-back shows the difference and asks you to revert it by hand. In other folders the row reads **Accepted · waiting for your commit**, and a roll-back reads **Rolled back · restored CLAUDE.md — commit it yourself**.

## When it's empty or wrong

- **Couldn't start the session: …** Your organization may not allow the agent, or the agent's command line is missing. Fix that, then press **Try Again**.
- **The session is not running.** The process ended, for example after a restart. Press **Resume**. A finished session offers only **New Tuning Session**.
- **No Tune button.** Analytics is off for this workbench; turn it on first.
- **"… has uncommitted changes — commit or discard them, then press Accept again."** The file has changes git has not committed, maybe from a running session. Commit or discard them, then press **Accept** again.
- **This workbench folder is not a git repository: …** Workbench files are edited only where you can review and commit the change, so the session cannot propose them for this folder.
- **The text changed since — this proposal is closed**. The file or text changed after the proposal was made; ask again.
- **"Codex sees this skill in two folders …"** The skill is in both `~/.agents/skills` and `~/.codex/skills`. Remove one copy.
- **It gives the text instead of a proposal.** A proposal never creates a new skill or a new `.watchtower/workflow.md`; the session can write one itself, but Watchtower will not measure it.
- **"Log in with `gh auth login` to let Watchtower open the pull request."** The GitHub CLI is missing or logged out, so **Accept** changed nothing. Log in, then press **Accept** again. Other refusals (**Retry**) mean GitHub did not answer, could not be reached, or refused the branch. Your files and the proposal are unchanged; a branch may already be on GitHub, and **Retry** reuses it.
- **Waiting for the merge** (yellow dot, next to the **PR #12** link) in **Accepted edits**. Merge the PR to start the measuring. After 30 days unmerged the row reads **Not merged in 30 days — not measured**. A PR closed without merging counts as rolled back (grey dot).
- **Accepted · waiting for your commit** in **Accepted edits** (other folders). Commit the file; after 30 days without a commit the row reads **Not committed in 30 days — not measured**.

## Related

- [Agent analytics](agent-analytics.md)
- [Agent coach](agent-coach.md)
- [Methodology](workbench/methodology.md)
- [Tune the Inbox](inbox-tune.md): the Inbox's **Tune** is a different thing, a chat that changes what lands in your Inbox

For developers: [docs/features/tuning-session.md](../../features/tuning-session.md)
