# Notifications module — layout to approve

Board target #1327. Approved direction (asks #1317–#1319): every notification kind is listed in one catalog. For each kind the user picks where it goes: Mac, iPhone, both, or neither. On top of that there are global rules. The settings live in the Go backend and are shared by the Mac and every linked iPhone. A spec follows this layout.

## Where it lives today

![Current tools group of the rail](current-rail-tools.png)

- **Mac settings.** Settings → Features → Notifications has eight switches: Pause, Decisions, Briefing, Workbench, Claude plan limits, Unknown voices, Meeting reminders and reminder minutes.
- **Kinds without a switch.** About fourteen kinds have no switch of their own: automations, transcripts, updates, account removal, target extraction and others.
- **iPhone.** One switch, **When work stops**. It covers only agent asks, permission requests, stopped or failed sessions and chat answers.

## Mac: a new **Notifications** item in the rail's tools group

![Mac mockup](mac-notifications.png) ([HTML](mac-notifications.html))

- **Placement.** A bell item sits last in the tools group (`SidebarDestination.toolItems`), after MCP Server. Workbench belongs to the main group, so "after Workbench" was not possible; the mockup already drew the bell last.
- **Permission banner.** When macOS has notifications turned off for Watchtower, a banner at the top offers **Open Settings**. This is the existing banner, moved here.
- **General card:**
  - **Pause all notifications.** Existing behaviour: it silences everything, including always-on alerts.
  - **Quiet hours.** New. A from–to time and a switch. During those hours only always-on alerts get through.
  - **Send to iPhone.** New. Either **When I'm away from this Mac**, which is today's rule, or **Always**. The caption counts the linked iPhones.
  - **Remind before a meeting.** The minutes setting, moved from the old settings page.
  - **Send Test Notification.** Moved from the old settings page.
- **By kind.** One card per category. Each row has two chips, **Mac** and **iPhone**, and each chip turns on or off on its own; both off means the kind is off.
  - The category header's chips switch every row in the card. A dashed chip means the rows are mixed.
  - **Always on.** A kind that cannot be silenced on the Mac shows "🔒 Always on · Mac" in place of the Mac chip.
  - **Disabled chip.** A chip is dimmed where that delivery does not exist. For example, a chat answer is an iPhone-only notification.
  - **Reset to defaults** restores the shipped defaults for every kind.
- **Categories and kinds:**
  - **Agents & Workbench:** agent question or ask, permission needed, session stopped or finished, session failed, target done, action awaits approval, chat answer ready.
  - **Meetings:** reminder, ended but still recording, transcript ready or failed, voices to label, call audio silent.
  - **Briefing & Decisions:** briefing ready, new decision.
  - **Automations:** run finished, automation turned off.
  - **Targets:** extraction ready or failed.
  - **Account & System:** plan limits, data removal after revoked access, update available, a phone asks to type on the Mac, Jira board settings changed.
- **Extra Mac states** (spec review round 1). Each is one caption line in the general card, under the row it belongs to:
  - Under **Pause all notifications**, when only this Mac is paused (an old Pause carried over): "Paused on this Mac only. Turn off, then on, to pause everywhere."
  - Under **Send to iPhone**, after a notice could not be handed to the iPhone: "Some notices could not be sent to iPhone · <time>". It clears after the next notice goes through.
  - Under **Quiet hours**: "In this Mac's time."
- **Limited by the organization** (pending ask #1325). When the company policy MobileSync = `workbench_only` is set, every non-agent kind's **iPhone** chip is disabled and its category card carries the caption "Your organization limits iPhone notifications to agent alerts." The iPhone's drill-in screens disable those switches and show the same sentence as their footer.
- **The old Settings → Notifications page** is replaced by one line, "Notifications moved to the sidebar", with a button that opens the new item.

## iPhone: Settings → Notifications

![iPhone mockup](iphone-notifications.png) ([HTML](iphone-notifications.html))

- **Notifications on this iPhone.** This is today's **When work stops** switch, renamed and widened to every kind. It is per phone, and turning it off affects nothing else.
- **For all devices.** Pause, quiet hours and the Send to iPhone mode. These are shared with the Mac, and a change made here applies there too.
- **By kind.** Category rows show how many kinds are on, for example "5 of 7". The drill-in screen has one **iPhone** switch per kind. Mac delivery is set on the Mac.
- **Pause on one device only.** **Pause all** reads on when either device is paused. When only one is, it carries a caption: "Paused on the Mac only." or "Paused on iPhones only."
- **Two read-only states.** In both, the shared rows show their last known values, disabled, and the device switch stays editable. Each has its own footer under **For all devices**:
  - No live connection to the Mac: "Connect to your Mac to change these."
  - The phone lacks the `permissions` grant: "This iPhone can view these settings but not change them."
