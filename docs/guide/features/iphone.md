# iPhone

The Watchtower iPhone app is a window onto your tower: your Mac or server running Watchtower. It shows what waits for you, lets you act on it, and records meetings.

## Why use it

You step away while a session waits on a question. The phone shows an orange card; a few taps answer it. **Record** sends a meeting's audio to your Mac for the transcript and recap.

## How it works

The Mac is the **hub**. With **Mobile sync** on, it puts asks, Workbench boards and sessions, calendar and recaps into your iCloud. The phone reads them and sends requests back; the Mac applies them when awake, in order on newer hubs ([not delivered](iphone-not-delivered.md)).

Everything is sealed with keys exchanged at linking; iCloud holds only ciphertext. The phone never gets terminal output or a raw transcript; a session's chat is the exception (below).

An answered ask waits as **Waiting for your tower** while it sleeps. A Mac checks for requests every 30 seconds and writes a heartbeat every 15 minutes.

### What the Mac shows about each phone

Settings → **Mobile** on the Mac lists each phone with how it syncs and who switched it last. A phone's row adds a line when something needs you. **Diagnostics** shows how fast the Mac handles phone actions; the timings stay on the Mac.

### Which builds pair

iCloud keeps Development and Production apart; records in one never reach the other. The downloaded (Developer ID) Mac app and a TestFlight or App Store phone build are both Production and pair.

A phone run from Xcode is Development and pairs only with a Development Mac. A mixed pair fails silently.

A Mac build without iCloud signing shows **Needs a signed build** and can't use iCloud. An unsigned phone build is a demo.

### Relay
<!-- learn: none -->

Relay is paid and faster than iCloud. See [iPhone: Relay](iphone-relay.md).

## Using it

### Link a phone
<!-- learn
id: iphone-link
title: Link your iPhone
text: Turn on **Mobile sync** in **Settings → Mobile**, press **Link a phone…** and scan the code.
area: iphone
level: basics
kind: feature
since: 0.24.0
action: hotkey:settings
done_when: iphone.paired
-->

1. On the Mac, turn on **Mobile sync** in Settings → **Mobile**.
2. Under **Phones**, press **Link a phone…**. The QR code lasts 10 minutes.
3. On the iPhone, tap **Scan the code on your tower** (or scan with the Camera app) and aim it at the code.
4. Check the phone's four-digit code matches the Mac's, choose [what it may do](../reference/settings.md#mobile), then click **Link** (or **Refuse**).
5. The phone shows **Linked to <Mac name>** and runs the [first sync](iphone-first-sync.md).

On the Mac's Apple ID, the phone syncs via private iCloud. With another, it joins the two folders the Mac shares. Failed phone recordings wait under **Recordings** (**Retry**, **Discard…**).

### Use the tabs
<!-- learn
id: iphone-answer-asks
title: Answer asks from your phone
text: A session's question shows under **Waiting for you** on the phone's **Inbox**; answer it and the session goes on.
area: iphone
level: basics
kind: feature
since: 0.24.0
-->
<!-- learn
id: iphone-record
title: Record a meeting on your iPhone
text: Tap **Record** on the next meeting in **Inbox** or **Apps**; your Mac transcribes and writes the recap.
area: iphone
level: next
kind: feature
since: 0.24.0
-->
<!-- learn
id: iphone-inbox-apps
title: Inbox and Apps on your phone
text: **Inbox** now starts with your sessions; **Apps** holds **Calendar**, **Recordings**, **Towers** and **Settings**.
area: iphone
level: basics
kind: feature
since: 0.30.0
replaces: [iphone-inbox-waiting]
changed: Now moved into Inbox; Calendar and Settings moved into Apps.
-->

- **Inbox** starts with your sessions: **Waiting for you**, **Working**, **Next meeting**, **Ended** ([Now and sessions](iphone-workbench.md#now-and-sessions)). Then your Mac's: **Waiting for you** (on **All**, week-old rows fold under **Older than 7 days**), **Today**, **Earlier** and **Folded by your rules** (the newest 200). **All ▾** picks a filter or folder; **Tune** changes what lands there. The badge counts waiting sessions and new Inbox rows. Swipe a row to act; an approval only opens. See [Inbox](inbox.md), [Tune](inbox-tune.md).
- **Workbench** lists your workbenches as cards. Each has **Sessions** (split like Inbox) and **Board**. A group's done sub-targets hide behind **Show done (N)**.
- **Chats** holds your AI chats; without Relay it says why it can't chat ([iPhone: AI chat](iphone-chat.md)).
- **Apps** (a round button by the tab bar, a fourth tab before iOS 26) shows your next meeting with **Record** and tiles **Calendar**, **Recordings**, **Towers**, **Settings** and **Usage** (limits, spend, [Mac load](mac-load.md)). **Calendar** lists events, prep and **Record**, kept 30 minutes past an unrecorded event's end. **Recordings** has **Record a voice note**.

Asks are questions, reviews (hold a paragraph to comment; **Request changes** needs a comment or note; with questions, no spec/plan, **Send answer** replaces **Approve**) and checks (**Works**, **Doesn't work**, **Didn't check** per step). Sent asks close; failed ones say why.

### Read a session's chat
A session opens as its chat, with a field to write to it and its report behind **⋯**. See [iPhone: the workchat](iphone-workbench.md).

### Let the phone do more
<!-- learn
id: iphone-start-session-any-task
title: Start sessions from your phone
text: Allow **Start sessions from this phone**, then start one from a target or with **No target** and a typed task.
changed: A session can start with no target: type the task on the phone.
replaces: [iphone-start-sessions]
area: iphone
level: power
kind: feature
since: 0.26.2
-->
<!-- learn
id: iphone-type-from-phone
title: Type into a session from the phone
text: Turn on **Type into sessions from this phone**, allow it on the Mac, then send a session a line.
changed: The Mac can now allow typing while you link the phone.
replaces: [iphone-type-into-sessions]
area: iphone
level: power
kind: feature
since: 0.36.0
-->

Three switches on the phone, under **Apps → Settings → Workbench**, also need the Mac's permission, given when linking or later with **Allow…**. The typing and permission switches start off either way.

- **Start sessions from this phone** starts a session on the Mac's default agent: from a target, or from the Workbench's **New session** with **No target** and a task you type, which names it. The Mac must allow typing and **Starting sessions**; until then **Start session** stays off and says why.
- **Type into sessions from this phone** sends a line to a running session. Until allowed, the Mac's row shows **Asks to type into sessions**. **Revoke** takes it back.
- **Answer permission prompts from this phone** answers them; until then approvals wait at the Mac, whose row shows **Asks to answer permission prompts**.

Without the typing switch, a running session's bottom bar says so, with **Turn On**. A server tower has no Settings window: the phone shows the `watchtower hub allow` command.

### Start a target's session
<!-- learn
id: iphone-start-opens-session
title: Start a session, land in its chat
text: Pick a target on the phone, press **Start session** and stay: its chat opens by itself, no extra tap.
changed: The session's chat now opens as soon as your tower has recorded the start, while setup still runs.
replaces: [iphone-start-from-target]
area: iphone
level: next
kind: feature
since: 0.37.3
-->

From a target, the sheet has a ready brief: press **Start session**. Stay and it opens: **Starting** during setup (over 3 minutes, check the tower), or why it failed. Editing the brief needs typing allowed.

### Read your timings
<!-- learn: none -->

**Apps → Settings → Diagnostics** times the last 7 days, on this iPhone only: "Action → result on screen" (p50, p90, "Tower's answer"), "Tap → shown on this iPhone" (sessions, board changes, asks, automations) and "Return to the app → data read"; the last two need the first. "Timings need an updated Watchtower on your tower." means none can be timed yet. **Battery** is here too.

### Link another tower, or unlink
<!-- learn
id: iphone-more-macs
title: Link up to four towers
text: In the phone's **Apps → Towers**, press **Add tower** and scan another code, then switch between them.
area: iphone
level: power
kind: feature
since: 0.24.0
-->
<!-- learn
id: iphone-tower-switcher
title: Switch towers from the status chip
text: With several towers linked, tap the status chip atop every tab to see them all and switch every tab.
area: iphone
level: next
kind: tip
since: 0.28.3
-->

**Apps → Towers** lists your towers. **Add tower** scans another code (up to four); drag to reorder. **Unlink** (or **Forget**, for one that removed the phone or is long offline) deletes its data from the phone and says how many unsent changes it lost. With several, the status chip atop every tab lists them and their waiting questions; tap one to switch.

On the Mac, **Remove…** next to a phone unlinks it. The phone keeps what it synced readable until you tap **Forget**. A phone on another Apple ID also leaves the Mac's iCloud sharing.

## When it's empty or wrong

- **The tower doesn't show up on the phone.** Check that Watchtower is open, **Mobile sync** is on, the Mac is awake, its build is signed and iCloud is on.
- **"This code expired" or "This code can't be used".** Press **New code** on the Mac and scan again. A code works for one phone. If it also says "This iPhone is already linked to <tower>", close the screen.
- **"Sign in to iCloud on this iPhone to use Watchtower".** The phone and the Mac both need an iCloud account ("Mobile isn't available on this Mac: iCloud is off.").
- **Another Apple ID won't link.** "This tower can't share with another Apple ID right now" means the Mac's share failed. Show a new code.
- **"<tower> hasn't synced for a day".** No heartbeat for a day. If the Mac changed iCloud account, link again.
- **"<tower> removed this phone".** Its data stays readable, nothing new arrives; **Forget** deletes it and clears the row.
- **"Your Mac has not allowed this phone to start sessions"** under **Start session**. Allow it on the Mac as above.
- **"<hub> works over Relay only".** That hub (a Linux box or a Mac without the app) needs Relay, which this version lacks; link it from its Mac app, if any.
- **Nothing updates.** Mobile stops when you quit Watchtower, not when you close its window.

Not syncing? See [The iPhone is not syncing](../troubleshooting/iphone-not-syncing.md).

## Related

- [iPhone: permission prompts and interrupts](iphone-agent-prompts.md)
- [iPhone: work alerts](iphone-alerts.md)
- [Foldable iPhone](iphone-foldable.md)
- [Menu bar and updates](menu-bar-and-updates.md) keeps the Mac running.

For developers: [docs/features/mobile-companion.md](../../features/mobile-companion.md)
