# Documentation

Where each document lives, who it is for, and when it is removed. For what the product is made of, start at the [module map](modules.md).

## Where to look

| Question | Read |
|---|---|
| How do I use the app? | [User guide](guide/README.md) |
| What parts and modules are there, and how critical is each? | [Module map](modules.md) |
| How does a feature work inside, and what are its limits? | [Feature notes](features/README.md) |
| What must not change without the owner? | [Behaviour contracts](inventory/README.md) |
| How do we build and test? | The rules: [CLAUDE.md](../CLAUDE.md). The details: [development.md](development.md) |
| What does a review check? | [Review rules](review/review-rules.md) |
| What is exposed to attack, and what risk is accepted? | [Security surfaces](security/surfaces.md), [accepted risks](security/accepted-risks.md) |
| How should a Mac screen look? | [Desktop style guide](design/desktop-style-guide.md) |
| Why was it built this way? | `superpowers/specs/` |

## Kinds of documents

| Folder | Holds | Kept true? | Removed |
|---|---|---|---|
| `guide/` | The user guide, shown in the app and on the site. Rules: [WRITING.md](guide/WRITING.md) | Yes, in the change that alters the behaviour | With the feature |
| `modules.md` | The map: parts, modules, level, data, effects | Yes, when a module appears, goes or changes its data or effects | Never |
| `development.md` | Build, test and database details behind `CLAUDE.md` | Yes | When no longer true |
| `features/` | One note per feature: how it works now, its contracts, its limits | Yes, in the change that alters the feature | With the feature |
| `inventory/` | Behaviour contracts and their guard tests | Yes. Only the owner approves a change to a contract | With the contract, by the owner's decision |
| `security/` | Surfaces, accepted risks, the review workflow | Yes | When no longer true |
| `review/` | Review rules, and the judge's log of lessons (not needed for feature work) | Yes | When no longer true |
| `design/` | The style guide; mockups and screenshots that a spec links to (`mockups/<feature>/`, `mobile/`, `shots/`) | The guide yes, mockups no | Mockups with their spec |
| `legal/`, `appstore/`, `mdm/` | Texts and files that users, Apple, Google or administrators get | Yes | When no longer in use |
| `examples/` | Files a user can copy | Yes | When no longer true |
| `superpowers/specs/` | The design of a change on the day it was approved | No: history | Kept |
| `superpowers/plans/` | The steps to build a spec | While the work is open | When the work is in `main` |
| `superpowers/research/`, `research/`, `superpowers/reviews/` | What was measured or studied on a date | No: history | Kept while a living document or a spec links to it |
| `incidents/` | What broke, why, and what was changed | No: history | Kept |

## Rules

1. **One fact, one place.** Say it where it belongs and link to it from the others. A feature note does not repeat the guide or the contract.
2. **A living document describes the product as it is now.** No dates of old changes, no "used to be": Git has that. A contract's changelog is the exception.
3. **No reports and no backlog in the repository.** Audit, review and run reports stay outside it. What must be done becomes a target on the workbench board; what was decided goes into the living document it concerns.
4. **A plan is removed in the last change of its work.** Before that, move what is still useful into the feature note.
5. **A new folder needs a row in the table above.** A new feature note needs a line in [features/README.md](features/README.md).
6. **Everything here is public and in English.** The rules on private data are in [CLAUDE.md](../CLAUDE.md).

CI checks links, repo paths in backticks, the feature index, note sizes and the table above on every change: `make docs-check` (`internal/docscheck`).
