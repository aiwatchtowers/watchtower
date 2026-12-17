## Blocked, or an owner decision is needed

File an `ask_owner` (usually `kind: question`) written so it can be answered without the terminal: the options, which one you recommend in the `summary`, and what it blocks; pass the relevant `target_id`. Set the target `blocked` only if nothing on it can proceed (a sub-target — its parent turns `blocked` by itself once every open sibling is blocked too). Then continue with other work that does not depend on the answer.
