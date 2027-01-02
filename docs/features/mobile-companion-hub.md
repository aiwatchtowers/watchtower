# Mobile: what the hub sends and what the Mac shows

The phone's view of the hub, and the Mac's screens over it. Part of [mobile-companion.md](mobile-companion.md). The hub itself (packages, sidecar, publishing, actions, pushes, CLI, hosts) is in [go-hub.md](go-hub.md) and its parts; routes and switches in [relay-client.md](relay-client.md); timing rules in [live-link.md](live-link.md); which events alert in [notifications.md](notifications.md).

## Session records (`terminal_session`)

Built by `internal/hub/slices/sources/terminal_session.go` for each agent session of a published workbench: every live one and every unfinished one Watchman covers, plus the newest 50 by `last_active_at` per workbench. Shell sessions are not published.

- **`starting`** is true while the hub holds a new session's start in flight. A missing key reads false.
- **`folder` and `parent_session_id`** appear only for a workbench with more than one live folder and for a sub-session. The phone shows the folder after the state caption, and a sub-session flat, as `from #<id>`.
- **`phone`** says what this agent takes from the phone: `input`, `input_while_working`, `permission_answer`, `interrupt`. It is the phone half of the agent's capability row. The hub's handlers refuse (`not_supported`) and hold lines by the same rows, and the phone shows the composer, Finish, the permission card and Interrupt by it.
  - Claude Code takes everything. Every other agent takes a line and Finish only while idle (the hub holds a line while it works), and no permission answer or Interrupt.
  - Three twins: Go `sessionagent.Caps.Phone`, Swift `AgentSessionCaps.phone`, the Kit's `TerminalSessionState.PhoneCaps`. The Kit fixture `workbench/phone_caps.json` pins them to one table.
- **`watch_issue` and `watch_help`** mark a working session that the Mac cannot watch. `watch_issue` is the code, a plain string to the phone, so a code newer than the app still works; `watch_help` is the text that the phone shows as given. Go `watchHelp` and the Desktop's `SessionStatePresentation.watchIssueHelp` are pinned to each other by `workbench/watch_help.json`. Codes: [adding-a-harness.md](adding-a-harness.md).
- **`report_merged`** is the report summary's count of tasks not done whose branch is already merged (0 when none). `report_merged_stale` is true only when the summary's `merged_stale` is set, and absent otherwise. The full report (`session_report`) carries `merged` in `progress` and in each phase but never a stale mark.

## Settings → Mobile on the Mac

The Desktop reads the hub only through `watchtower hub … --json` and the control socket, never `hubstate.db` (`DesktopNeverOpensTheSidecarTests`): `HubCenter` (the `desktop_watch` stream and `hub status`), `MobileSettingsModel` through `MobileHubCLI`, `MobilePairingModel` (`hub pair --stream`), `PhoneRecordingQueue`, `HubKeepAwake`, `HubAdoptionDriver`.

The lines are in `MobileSettingsModel+Indicators.swift`. Each states one fact, and any combination may show at once.

- **Relay row**
  - "Connected · last change delivered <age> ago", "Connecting to Relay…" or "Relay unavailable for <N> min. Phones keep their changes and send them when it is back."
  - "Relay has no notifications configured." while `push_off`.
  - "This Mac's Relay storage is full (5 GB). New changes are not sent until older recordings are removed." while `quota_hub`.
- **Per phone**
  - "In touch <age> ago · <model> · Watchtower <version>", and "Work alerts: on" or "off" "(set on the phone)".
  - "<name>'s Relay mailbox is full."
  - "Doesn't get updates: this Mac runs over Relay. …" only when `paying` is false. Null means unknown and shows nothing.
  - "On this Mac's side, <N> actions from this phone are not applied yet."
  - "Notifications aren't set up on this iPhone. Open Watchtower on it once." (`no_token`) or "Last alert: sent to relay" (`accepted`), never for a phone without a subscription.
  - "Notifications are off on this iPhone. Turn them on in iOS Settings → Watchtower." The phone reads the iOS permission at launch and on each return to the foreground (`DeviceSettings.noteNotificationPermission`) and sends `notifications_off` in its `device` record, omitted while the permission is not determined. iOS tells an app nothing while it is not running, so a change shows after the next launch.
  - "Apple refuses alerts to this iPhone (<reason>) since <d MMM, HH:mm>.", with "This is a relay setup problem, not your phone." for `BadEnvironmentKeyInToken`, `InvalidProviderToken`, `TopicDisallowed`, `BadTopic` and `provider_token_*`.
- **Diagnostics** (`MobileDiagnosticsModel` over `hub diagnostics --days 7 --json`, read-only): "Content-free timings kept on this Mac only.", one row per step and transport with p50, p90 and the number of samples, and two warnings: "This Mac's part alone is over the 500 ms goal." when the relay's `read_saved` p50 is 500 ms or more, and "<N> alerts were dropped because too many were waiting." (`push_overflow_expired`).

## Phone recordings on the Mac

A phone upload becomes a job in the sidecar's queue. The Desktop's `PhoneRecordingQueue` claims it (`hub recording claim`), transcribes it and finishes it (`hub recording finish`); progress goes to the phone in the `recording_job` slice. The owner's switch is `hub recordings on|off` (the heartbeat's `capabilities.recordings`). See [mobile-companion-recordings.md](mobile-companion-recordings.md) and [meeting-transcriber.md](meeting-transcriber.md).
