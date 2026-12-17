## Setup

Run this when the owner asks you to set the workbench up — the first-run prompt reads "Set up this Watchtower workbench using the watchtower-workbench skill." — or when `workbench_info` shows an empty description.

1. Call `workbench_info` and `workbench_board`. If the workbench already has a description and a board, say so and stop: setup is done.
2. Read what the folder says about itself: the README, CLAUDE.md or AGENTS.md, and the index of `docs/` if there is one. Skim; do not read the whole tree.
3. Call `update_workbench` with a description of two to four sentences: what this is, who it is for, and where it stands now.
4. Call `add_workbench_source` for each source the docs **clearly name**: a Slack channel, a Jira project key, a Confluence space, a person who owns part of the work, a key link (repository, design document, dashboard). Never guess a source from a vague mention — list the ones you are unsure of for the owner instead. The Slack channels, Jira projects and Confluence spaces you add make `search_knowledge` rank their threads, issues and pages first in this workbench (hits marked `in_scope`; `workbench_scope: only` keeps just those, `off` ignores them) and put their recent activity in the session brief.
5. Propose a first board in the terminal: three to seven top-level targets for the work that is actually open (from TODOs, open issues the docs name, a roadmap), each with at most a few sub-targets and a priority (`high` for what should come first, `low` for what can wait, `medium` otherwise), as a short indented list. Then ask the owner whether to create it with `ask_owner` (`kind: question`, options such as "create it as proposed" and "I will send edits"), and end the turn.
6. Only after the owner agrees (`get_ask`) — and with their edits — call `create_targets` once with the whole tree. Then show the owner the board with the ids you got back.

During setup, create no targets and add no comments before the owner has answered step 5.
