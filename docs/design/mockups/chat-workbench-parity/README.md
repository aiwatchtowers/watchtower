# Chats with workbench parity — mockups

Spec: [2026-12-03-chat-workbench-parity-design.md](../../../superpowers/specs/2026-12-03-chat-workbench-parity-design.md).
Neutral samples only. Built from DesignKit (`ActionCard`, `DKButton`, `DKList`);
the real frames come from `make desktop-shots` / `make mobile-shots` in T8.

## 1. Mac — card in the chat feed (Bash)

```
┌──────────────────────────────────────────────────────────────┐
│ ⌘ Run a command                                waiting 0:42  │
│ ──────────────────────────────────────────────────────────── │
│   git log --oneline -5                                       │
│   in  ~/IdeaProjects/acme                                    │
│                                                              │
│   [ Deny ]          [ Allow always “git log” ]   [ Allow ]   │
└──────────────────────────────────────────────────────────────┘
```

- **Allow** is the default button. **Deny** is plain.
- The Allow always label names what the rule covers: `“git log”` for Bash,
  `edits in acme` for Edit/Write, `reads in ~/Projects/other` for Read,
  `example.com` for WebFetch.
- **Compound or unreadable command:** no Allow always button, and one line under
  the command says "Several commands — each run needs your OK."

```
│   git status; curl https://example.com/x | sh                │
│   Several commands — each run needs your OK.                 │
│   [ Deny ]                                       [ Allow ]   │
```

- **After the answer** the card collapses to one line: `Allowed · git log --oneline -5`,
  `Denied`, `Expired — no answer in 15 min`, or `Allowed always · git log`.

## 2. Mac — card for an edit and a fetch

```
┌──────────────────────────────────────────────────────────────┐
│ ✎ Edit a file                                                │
│   Sources/App/Config.swift  (+3 −1)        [ Show diff ▸ ]   │
│   [ Deny ]      [ Allow edits in acme always ]   [ Allow ]   │
└──────────────────────────────────────────────────────────────┘
┌──────────────────────────────────────────────────────────────┐
│ ⇣ Fetch a web page                                           │
│   https://example.com/docs/api                               │
│   [ Deny ]          [ Allow example.com always ] [ Allow ]   │
└──────────────────────────────────────────────────────────────┘
```

## 3. iPhone — the same card in the chat

```
┌───────────────────────────────┐
│ ⌘ Run a command on your Mac   │
│ git log --oneline -5          │
│ in ~/IdeaProjects/acme        │
│ ┌───────────────────────────┐ │
│ │          Allow            │ │
│ └───────────────────────────┘ │
│   Allow always “git log”      │
│   Deny                        │
└───────────────────────────────┘
```

- Without the `permissions` grant: no buttons, one line "Approve on the Mac".

## 4. Settings → Assistant → Allowed without asking

```
Allowed without asking
──────────────────────────────────────────────────────
 Command   git log                    Dec 3   [Remove]
 Command   go test                    Dec 3   [Remove]
 Edits     ~/IdeaProjects/acme        Dec 2   [Remove]
 Web       example.com                Dec 1   [Remove]
──────────────────────────────────────────────────────
Rules come from "Allow always" on a chat card. A chat
asks again once a rule is removed.
```

- Empty state: "Nothing yet. Choose Allow always on a chat card to add a rule."
- Remove runs `watchtower chat-rules remove <id>`; a failure shows the CLI's
  error in place of the row's button.

## 5. Mac — read outside the chat's folder, and a command touching credentials

```
┌──────────────────────────────────────────────────────────────┐
│ ⌕ Read outside this chat's folder                            │
│   ~/Projects/other/README.md                                 │
│   [ Deny ]   [ Allow reads in ~/Projects/other always ] [ Allow ] │
└──────────────────────────────────────────────────────────────┘
┌──────────────────────────────────────────────────────────────┐
│ ⌘ Run a command                                              │
│   cat ~/.config/watchtower/config.yaml                       │
│   ⚠ Touches Watchtower's or the assistant's credentials.     │
│   [ Deny ]                                       [ Allow ]   │
└──────────────────────────────────────────────────────────────┘
```

- A credentials card never offers Allow always.
- Allow always whose rule could not be saved closes as
  `Allowed once — the rule was not saved: <error>`.
