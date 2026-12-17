# Methodology

The methodology is the set of working rules an agent follows in a workbench: how features become targets, whether it must ask you instead of typing questions, and whether it must report when done. You set it once per workbench, or let a file in the repository set the methodology and rules for the whole team.

## Why use it

Different teams want different agents. One wants the full flow of features, specs, plans and reviews. Another wants the agent to follow the repository's own rules and nothing else. The methodology lets you choose, without editing skill files by hand.

## How it works
<!-- learn
id: methodology-finish-whole-target
title: Agents finish the whole target
text: With **Finish check** on, an agent finishes only when every sub-target is closed and checked against the AI overview.
area: development
level: next
kind: tip
since: 0.25.0
action: nav:projects
-->

Three settings apply to every session of a workbench:

| Setting | Values | What it does |
|---|---|---|
| **Methodology** | `watchtower-flow` (default), `none` | `watchtower-flow` installs a second skill: features, specs and plans become targets, and work goes to `in_review` for a reviewer. `none` leaves only the core workbench skill and your folder rules. |
| **Ask guard** | `strict` (default), `soft`, `off` | What happens when the agent ends a turn with a request in plain text. `strict` sends it back until the agent files an [ask](asks.md). `soft` sends nothing back and raises the question as an ask for you; Claude Code's question dialog works while you are in the session. `off` checks nothing and allows the agent's own question tool. |
| **Finish check** | `on` (default), `off` | `on` sends back a turn that reports the work complete without calling `finish_session`, and lets the agent finish only the whole target it was started for: every sub-target closed or blocked, and its changes checked against the reviewer's AI overview. What it leaves comes to you as one ask. `off` skips both, and an unfinished session ends as **Idle** with no summary. |

Each setting comes from the first of three places that has it:

1. **Your setting** in **Project Setup…**. It wins.
2. **The folder file** `.watchtower/workflow.md`, committed with the code, so a team shares it. It sets only **Methodology**.
3. **The built-in default**.

Only your own setting can turn the ask guard or the finish check down. Anyone who can change the repository can change the file, including the agent in its own worktree, so the file's `ask_guard` and `finish_check` keys are ignored. A workbench whose file already turned a check down when you updated Watchtower keeps it: that value became your own setting, once, and **Project Setup…** shows it as **Carried over from workflow.md on** the date.

The file is a short frontmatter, then free text. The text is the team's rules for agents. The brief shows it as the team's rules, not as your words. Every session's brief shows them, up to about 1,200 characters; longer text becomes a pointer to the file. The file is read up to 64 KiB, and a symlink or special file is ignored.

The agent never changes these settings. If anything about them cannot be read, the session runs as strict and on, never weaker.

## Using it
<!-- learn
id: methodology-agent-settings-page
title: Choose how strict agents are
text: Open **Project Setup…** in a workbench's **…** menu to pick the methodology, ask guard and finish check.
area: development
level: power
kind: feature
since: 0.26.0
replaces: [methodology-agent-settings]
changed: Agent Settings became the Workflow section of **Project Setup…**, behind the gear of the **Watchman** tab.
action: nav:projects
-->
1. Open the **…** menu in the workbench's title row and choose **Project Setup…** (or the gear in the **Watchman** tab). **Project setup** opens in place of the workspace; these settings are its **Workflow** section.
2. Pick a value for **Methodology**, **Ask guard** and **Finish check**. **From folder file** (for **Methodology**) and **Default** (for the checks) mean "do not override", and show the current value and where it comes from.
3. **Create workflow.md** writes a template with every key commented out. Edit it, and commit it. The button reads **Open workflow.md** once the file exists.
4. Each change is saved at once. Press **✕** (**Back to the feed**) or Esc to go back to the **Watchman** tab.

A methodology change reinstalls the folder's skills. A session worktree takes the change when it is next set up.

The `watchtower-workbench` skill keeps only what nearly every session needs. Its rare parts (first setup, the full tool notes, the design, spec and plan review rules, fixing the board after a merge, images) are served on demand: the agent reads one through `load_skill` when it reaches that step. A skill you edited keeps its old full text.

## When it's empty or wrong

- **"workflow.md was ignored: …".** The file is malformed or unsafe to read. The built-in defaults apply until you fix it.
- **"workflow.md is longer than 64 KiB".** Only the first 64 KiB is read.
- **"workflow.md asks for ask_guard: off; that is ignored".** The file tries to turn a check down, which only your setting can do. To keep the check off, pick **Off** under **Ask guard** or **Finish check** yourself. The note goes away once you pick a value.
- **"Your edited watchtower-flow skill was kept; delete it yourself to drop the methodology."** With **Methodology** at `none`, a flow skill you edited stays. Delete it to remove it.
- **"The setting was saved, but the folder's skills were not updated".** Use **Re-run Setup** in the **…** menu.
- **Soft raises nothing.** Under `soft`, a question becomes an ask only in Watchtower's own terminals and while Watchtower is running.

## Related

- [The ask guard](ask-guard.md): what the ask guard protects.
- [Your instructions](instructions.md): your own standing directions; `workflow.md` here is the team's folder rules, committed with the code.
- [Sessions](sessions.md): **Finished** and **Idle** states.
- [Workbench](README.md)

For developers: [docs/features/workbench.md](../../../features/workbench.md)
