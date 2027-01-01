# Workbench: session input and permission answers from the phone

Two things the owner can do to a running session from the linked iPhone: send a line, and answer a permission prompt. The contracts PROJ-16 (lines) and PROJ-21 (permission answers) in [docs/inventory/workbench.md](../inventory/workbench.md) hold every condition and guard; read them before you change anything here. The hub and the phone app are in [mobile-companion.md](mobile-companion.md) and [go-hub.md](go-hub.md). Specs: [phone input](../superpowers/specs/2026-10-07-mobile-poc-design.md) (§6.6), [permission answers](../superpowers/specs/2026-10-17-phone-permission-answers-design.md). Part of [workbench.md](workbench.md).

## Lines

- Only a phone that the owner allowed on the Mac may send. The line uses the same delivery as an ask's answer (PROJ-12), and never answers a permission prompt.
- Which agent takes phone lines, and which takes them while it works, is a field of the capability row (`internal/sessionagent/agent_capabilities.json`), never an `if` on the agent's name. An agent without it is refused `not_supported`.
- When the session cannot take the line now, the hub holds it with a reason and tries again; it fails after 24 h (`SessionRequestMaxAge`), on a revoke, or when the session stops.

## Permission prompts

- A synchronous `PermissionRequest` hook, `workbench permission-wait` (`cmd/workbench_permission_wait.go`), records the request in `permission_requests` and polls the row every second. It prints an allow or deny decision only when the row was decided from outside; when the Mac answered first it prints nothing.
- Every failure is one line on stderr and exit 0, so the prompt simply stays on the Mac. A SIGTERM closes the row as `expired`.
- It writes the "Needs approval" state at once, without waiting for Claude Code's later notification.
- Deciders: the phone (through the hub), the Workchat card on the Mac, and Watchman for a session handed to it. All use a compare-and-set on `status = 'pending'`; the first one wins.
- A shortened request, and an edit of a file that can run code or change permissions (agent folders, git hooks, shell rc files, `.mcp.json` and others), cannot be allowed from the phone: `answer_on_mac`. Deny always works.
- The phone's **Interrupt** sends one Esc. It is dropped when older than 120 s, because a late Esc would stop another turn.
- The hook is installed only with the state hooks and only for agents with `permission_wait` in their capability row. `integrate status --json` reports it, and a folder without it is offered Repair.

## Code and tests

- Hub: `internal/hub/actions/handlers/session_input.go`, `internal/hub/actions/handlers/permission.go`, `internal/hub/actions/handlers/allowrule.go`. The line gate shared with agent messages: `internal/sessionline`.
- Guards: `TestProj16_*`, `TestProj21_*`.
