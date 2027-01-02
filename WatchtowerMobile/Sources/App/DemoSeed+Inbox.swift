import Foundation
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync

// MARK: - The phone Inbox (mobile Inbox spec §7, mockups §1–§6)

extension DemoSeed {
    /// The demo hub's Inbox as the hub publishes it (`inbox_folder` and `inbox_card` records, the generated
    /// `Folder` and `Card` JSON): the root with Waiting for me (three rows wait), the legacy entries (Morning
    /// brief, Track my threads, Idea finder) and an automation's card; Needs approval with four approvals waiting (two proposals,
    /// a failed one and a due reminder); the owner's folders (Release acme 2.0 with QA under it, Blockers, Team); an
    /// artifact with every block kind across two cards, and one this build cannot read. Neutral samples only.
    enum Inbox {
        static let rootID: Int64 = 1
        static let approvalsID: Int64 = 2
        static let releaseID: Int64 = 3
        static let blockersID: Int64 = 4
        static let teamID: Int64 = 5
        static let qaID: Int64 = 6
        static let reportsID: Int64 = 7

        static let waitingForMe = "o201"
        static let roundup = "o205"
        static let checklist = "o206"
        static let sprintBoard = "o209"
        static let brief = "brief-today"
        static let tracks = "tracks"
        static let ideas = "ideas"
        static let slackProposal = "a101"
        static let replyProposal = "a102"
        static let weeklyReport = "o901"

        /// The heartbeat's capabilities on a hub that publishes the Inbox (and chat, and its Mac's load).
        static let capabilities = HeartbeatCapabilities(chat: "on", inbox: "on", macLoad: "on")

        static func feed(now: Date) -> Feed {
            Feed(v: 1, builtAt: stamp(now), folders: folders(), cards: cards(now: now))
        }

        /// The hub's records of `feed(now:)`; in a Debug build launched with `-demo.inbox older-fold`, of
        /// `olderFoldFeed(now:)` instead (Home switches Task 4's screenshots).
        static func records(now: Date) throws -> [CloudRecord] {
            try records(of: launchFeed(now: now), now: now)
        }

        /// The launch argument (`UserDefaults`' argument domain) that picks the demo's Inbox.
        static let launchFeedKey = "demo.inbox"

        static func launchFeed(now: Date, defaults: UserDefaults = .standard) -> Feed {
            #if DEBUG
            if defaults.string(forKey: launchFeedKey) == "older-fold" { return olderFoldFeed(now: now) }
            #endif
            return feed(now: now)
        }

        /// `feed`'s records as `InboxSource` writes them: each folder with its cards' ids in the feed's order and its
        /// `FolderMore` entries summed (`more`, `more_waiting`, `more_waiting_older`), the root's with the feed's own
        /// `setup` and `folded`; the cards order-free.
        static func records(of feed: Feed, now: Date) throws -> [CloudRecord] {
            let encoder = JSONEncoder()
            let cards = feed.cards
            let cut = feed.more ?? []
            let folders = try feed.folders.map { folder in
                var object = try JSONSerialization.jsonObject(with: try encoder.encode(folder)) as? [String: Any] ?? [:]
                object["card_ids"] = cards.filter { $0.folderID == folder.id }.map(\.id)
                let more = cut.filter { $0.folderID == folder.id }
                if !more.isEmpty {
                    object["more"] = more.reduce(0) { $0 + $1.count }
                    object["more_waiting"] = more.reduce(0) { $0 + $1.waiting }
                    object["more_waiting_older"] = more.reduce(0) { $0 + $1.waitingOlder }
                }
                if folder.kind == .root {
                    if let setup = feed.setup {
                        object["setup"] = try JSONSerialization.jsonObject(with: try encoder.encode(setup))
                    }
                    if let folded = feed.folded {
                        object["folded"] = folded
                    }
                }
                let payload = try JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])
                return CloudRecordFactory.record(for: SliceRecord(kind: .inboxFolder, id: String(folder.id), modifiedAt: now, payload: payload))
            }
            let cardRecords = try cards.map { card in
                CloudRecordFactory.record(for: SliceRecord(kind: .inboxCard, id: card.id, modifiedAt: now, payload: try encoder.encode(card)))
            }
            // The past brief days the hub keeps for the phone, one record per date.
            let dayRecords = try briefDays(now: now).map { date, card in
                CloudRecordFactory.record(for: SliceRecord(kind: .inboxBriefDay, id: date, modifiedAt: now, payload: try encoder.encode(card)))
            }
            return folders + cardRecords + dayRecords
        }

        static func folders() -> [Folder] {
            [
                folder(rootID, .root, "Inbox", parent: nil, position: 0, count: 5, waiting: 3),
                folder(approvalsID, .approvals, "Needs approval", parent: rootID, position: 0, count: 4, waiting: 4),
                folder(releaseID, .owner, "Release acme 2.0", icon: "flag", parent: rootID, position: 1, count: 2),
                folder(blockersID, .owner, "Blockers", icon: "shippingbox", parent: rootID, position: 2, count: 1),
                folder(teamID, .owner, "Team", icon: "person.2", parent: rootID, position: 3, count: 0),
                folder(qaID, .owner, "QA", icon: "testtube.2", parent: releaseID, position: 0, count: 0)
            ]
        }

        static func cards(now: Date) -> [InboxCard] {
            grouped(rootCards(now: now) + approvalCards(now: now) + folderCards(now: now), now: now)
        }

        // MARK: The root

        static func rootCards(now: Date) -> [InboxCard] {
            [
                card(
                    waitingForMe, rootID, .artifact, "Waiting for me", source: "Waiting for me", at: now.addingTimeInterval(-360),
                    living: true, unread: true, pinned: true, waiting: waitingRefs.filter(\.waits).count,
                    automation: CardAutomation(id: 1, name: "Waiting for me", builtinID: "waiting-for-me", runID: 0), blocks: waitingBlocks,
                    refs: waitingRefs
                ),
                shortBriefCard(now: now),
                card(
                    tracks, rootID, .legacy, "Track my threads", source: InboxText.withNews(2), at: now.addingTimeInterval(-4_200),
                    blocks: tracksBlocks, refs: [
                        ref(.track, 501, waits: false, title: "Budget approval for Q1", subtitle: "Finance asked for the revised numbers by Friday."),
                        ref(.track, 502, waits: false, title: "Hiring: backend role", subtitle: "Second-round slot moved to Thursday."),
                        ref(.track, 503, waits: false, title: "Office move", subtitle: "Track")
                    ],
                    legacy: LegacySection(kind: .tracks, items: [], attention: [], history: [], historyMore: false, dayTitle: "")
                ),
                card(
                    ideas, rootID, .legacy, "Idea finder", source: InboxText.toJudge(1), at: now.addingTimeInterval(-4_800),
                    blocks: ideasBlocks,
                    refs: [
                        ref(.idea, 601, waits: true, ideaKind: "idea", ideaStatus: "proposed", title: "Self-serve release notes page",
                            subtitle: "Idea · proposed · from #acme-release"),
                        ref(.idea, 602, waits: false, ideaKind: "idea", ideaStatus: "active", title: "Shared on-call calendar",
                            subtitle: "Idea · active"),
                        ref(.idea, 603, waits: false, ideaKind: "decision", ideaStatus: "active", title: "Keep the old login page until 2.1",
                            subtitle: "Decision")
                    ],
                    legacy: LegacySection(kind: .ideas, items: [], attention: [], history: [], historyMore: false, dayTitle: "")
                ),
                card(
                    roundup, rootID, .artifact, "Weekly mail roundup", source: "Weekly mail roundup", at: now.addingTimeInterval(-7_200),
                    unread: true, automation: CardAutomation(id: 12, name: "Weekly mail roundup", builtinID: "", runID: 12),
                    blocks: roundupBlocks, preview: "Three threads need an answer",
                    actions: [
                        CardAction(index: 0, kind: "reply", label: "Draft replies", state: .enabled, detail: "ready", note: "", until: ""),
                        CardAction(index: 1, kind: "target", label: "＋ Task", state: .enabled, detail: "idle", note: "", until: ""),
                        CardAction(index: 2, kind: "chat", label: "Chat", state: .macOnly, detail: "", note: "", until: "")
                    ]
                )
            ]
        }

        /// One Waiting for me row (mockup §2): who · where, the text, the age (warning past 24 h), its trigger.
        struct WaitingRow {
            let id: Int64
            let who: String
            let text: String
            let age: String
            let tone: String
            let trigger: String
        }

        static let waitingRows = [
            WaitingRow(
                id: 301, who: "Colleague A in #acme-release", text: "Can you sign off the 2.0 checklist before 15:00? QA is done on our side.",
                age: "26 h", tone: "warning", trigger: "mention"),
            WaitingRow(
                id: 302, who: "Colleague B in a DM", text: "Quick one: are we keeping the old login page after 2.0?", age: "5 h", tone: "neutral",
                trigger: "dm"),
            WaitingRow(
                id: 303, who: "ACME-412 — mentioned you", text: "@owner which build fixed the login loop?", age: "3 h", tone: "neutral",
                trigger: "jira_comment_mention"),
            WaitingRow(
                id: 304, who: "partner@example.com — Contract renewal", text: "Need your answer this week", age: "1 h", tone: "neutral",
                trigger: "email_received")
        ]

        static var waitingBlocks: [[String: Any]] {
            [list(rows: waitingRows.map { row in
                // As the Waiting for me recipe writes a row (`titleOf`): "<who> in #channel", "<who> in a DM", "<key> — …",
                // "<address> — <subject>" as its title, the message as its subtitle.
                ["title": row.who, "subtitle": row.text, "badge": ["text": row.age, "tone": row.tone], "link": "", "actions": [],
                 "ref": ["kind": "inbox_item", "id": row.id]]
            })]
        }

        static var waitingRefs: [RefFacts] {
            waitingRows.map { row in
                ref(.inboxItem, row.id, waits: row.id != 304, reply: row.id != 304, link: "https://example.com/acme/thread/\(row.id)",
                    trigger: row.trigger, title: row.who, subtitle: row.text)
            }
        }

        /// One Morning brief plan item.
        struct PlanRow {
            let id: Int64
            let title: String
            let start: Date
            let done: Bool
        }

        static func legacyBrief(now: Date) -> InboxCard {
            let calendar = Calendar.current
            let day = calendar.startOfDay(for: now)
            let at = { (hour: Int, minute: Int) in day.addingTimeInterval(TimeInterval(hour * 3_600 + minute * 60)) }
            let plan = [
                PlanRow(id: 401, title: "Review ACME-412 fix", start: at(9, 0), done: true),
                PlanRow(id: 402, title: "Standup", start: at(9, 30), done: true),
                PlanRow(id: 403, title: "Sign off the 2.0 checklist", start: at(11, 0), done: false),
                PlanRow(id: 404, title: "1:1 with colleague B", start: at(14, 0), done: false)
            ]
            // As Go's day card carries them: the items with no subtitle, the rows as `inboxlegacy.Project` draws them
            // ("✓ " on a done one), and each item's row facts — shown, never waiting, titled (`planItemFacts`).
            let items = plan.map {
                LegacyItem(
                    refKind: .planItem, id: $0.id, title: $0.title, subtitle: "", preview: "", stamp: stamp($0.start), end: "",
                    unread: false, high: false, stopped: false, done: $0.done, date: "", older: false
                )
            }
            let rows: [[String: Any]] = plan.map { item in
                ["title": (item.done ? "✓ " : "") + item.title, "actions": [], "ref": ["kind": "plan_item", "id": item.id]]
            }
            let blocks: [[String: Any]] = [
                ["type": "heading", "text": "Plan · 2 of 4", "level": 2],
                list(rows: rows),
                ["type": "heading", "text": "Attention", "level": 2],
                ["type": "text", "markdown": "Release 2.0 tag waits on your sign-off; the docs link is the only red item."]
            ]
            return card(
                brief, rootID, .legacy, InboxText.legacyBriefTitle, source: "Plan: 2 of 4 done", at: at(8, 2), unread: true,
                blocks: blocks, refs: plan.map { ref(.planItem, $0.id, waits: false, title: $0.title) },
                legacy: LegacySection(
                    kind: .morningBrief, items: items, attention: [], history: briefHistory(now: now), historyMore: false,
                    dayTitle: "2 meetings · 1 urgent"
                )
            )
        }

        /// The brief as a tower with the short brief sends it (mockup short-brief §6 left): an answer, a personal target
        /// and the meeting the owner runs, over the same plan.
        static func shortBriefCard(now: Date) -> InboxCard {
            legacyBrief(now: now, short: ShortBrief(lines: shortLines(now: now), waiting: 0, sentence: .unknown(""), restOpen: false),
                        dayTitle: "3 things for today")
        }

        /// `legacyBrief` with `short`, its row reading `dayTitle`.
        static func legacyBrief(now: Date, short: ShortBrief, dayTitle: String) -> InboxCard {
            var card = legacyBrief(now: now)
            card.title = shortBriefTitle
            card.legacy?.short = short
            card.legacy?.dayTitle = dayTitle
            return card
        }

        /// Go's title of a brief card.
        static let shortBriefTitle = "Morning brief"

        static func shortLines(now: Date) -> [BriefLine] {
            let tomorrow = Calendar.current.date(byAdding: .day, value: 1, to: now) ?? now
            return [
                briefLine("Answer Colleague A about the release review", "They asked yesterday and the release is today at 15:00.",
                          .reply, .inboxItem, "301"),
                briefLine("Finish the budget draft", "Due tomorrow", .open, .target, "431",
                          detail: "The draft for the first quarter, with the hiring plan.", due: civilDate(tomorrow)),
                briefLine("Prepare for \"Acme roadmap review\"", "You run it", .prepare, .event, "demo-evt-roadmap",
                          start: stamp(now.addingTimeInterval(1_500)))
            ]
        }

        static func briefLine(
            _ title: String,
            _ reason: String,
            _ action: BriefAction,
            _ kind: BriefRefKind,
            _ id: String,
            link: String = "",
            detail: String = "",
            due: String = "",
            start: String = ""
        ) -> BriefLine {
            BriefLine(
                title: title, reason: reason, action: action, refKind: kind, refID: id, link: link, detail: detail, due: due, start: start
            )
        }

        /// The brief's History: ten past days, newest first, the second one unread.
        static func briefHistory(now: Date) -> [BriefDay] {
            let titles = [
                "2 meetings · release review", "4 meetings · 1 urgent", "Your day", "3 meetings", "1 meeting · 2 urgent",
                "Your day", "2 meetings", "5 meetings · 1 urgent", "Your day", "3 meetings"
            ]
            let calendar = Calendar.current
            return titles.enumerated().map { offset, title in
                let day = calendar.date(byAdding: .day, value: -(offset + 1), to: calendar.startOfDay(for: now)) ?? now
                let date = civilDate(day)
                return BriefDay(date: date, stamp: stamp(day.addingTimeInterval(8 * 3_600)), unread: offset == 1, title: title)
            }
        }

        /// The past days the hub keeps for the phone (`inbox_brief_day`): the 7 newest of the History, each its day's
        /// card, by date.
        static func briefDays(now: Date) -> [String: InboxCard] {
            var days: [String: InboxCard] = [:]
            for day in briefHistory(now: now).prefix(InboxBriefHistory.phoneDays) {
                var card = legacyBrief(now: now)
                card.id = InboxBriefHistory.cardID(day.date)
                card.title = shortBriefTitle
                card.stamp = day.stamp
                card.unread = day.unread
                card.group = .earlier
                card.legacy?.history = []
                card.legacy?.dayTitle = day.title
                // A past day: what is still open of it, else the full brief open (C82).
                let left = days.isEmpty ? [shortLines(now: now)[1]] : []
                card.legacy?.short = ShortBrief(lines: left, waiting: 0, sentence: .unknown(""), restOpen: left.isEmpty)
                days[day.date] = card
            }
            return days
        }

        /// "2026-11-27" of `date`'s day here.
        static func civilDate(_ date: Date) -> String {
            let parts = Calendar.current.dateComponents([.year, .month, .day], from: date)
            return String(format: "%04d-%02d-%02d", parts.year ?? 0, parts.month ?? 0, parts.day ?? 0)
        }

        static var tracksBlocks: [[String: Any]] {
            [
                list(rows: [
                    ["title": "Budget approval for Q1", "subtitle": "Finance asked for the revised numbers by Friday.",
                     "badge": ["text": "2 new", "tone": "info"], "tone": "info", "link": "", "actions": [], "ref": ["kind": "track", "id": 501]],
                    ["title": "Hiring: backend role", "subtitle": "Second-round slot moved to Thursday.",
                     "badge": ["text": "1 new", "tone": "info"], "tone": "info", "link": "", "actions": [], "ref": ["kind": "track", "id": 502]],
                    ["title": "Office move", "subtitle": "Track", "link": "", "actions": [], "ref": ["kind": "track", "id": 503]]
                ], empty: "No tracks"),
                list(title: InboxText.stopped(3), rows: [
                    ["title": "Vendor renewal", "link": "", "actions": []],
                    ["title": "Old CI runners", "link": "", "actions": []],
                    ["title": "Team offsite", "link": "", "actions": []]
                ], empty: "")
            ]
        }

        static var ideasBlocks: [[String: Any]] {
            [
                list(title: InboxText.toJudgeHeader(1), rows: [
                    ["title": "Self-serve release notes page", "subtitle": "Idea · proposed · from #acme-release", "tone": "warning",
                     "link": "", "actions": [], "ref": ["kind": "idea", "id": 601]]
                ], empty: ""),
                list(title: InboxText.recent, rows: [
                    ["title": "Shared on-call calendar", "subtitle": "Idea · active", "link": "", "actions": [], "ref": ["kind": "idea", "id": 602]],
                    ["title": "Keep the old login page until 2.1", "subtitle": "Decision", "link": "", "actions": [],
                     "ref": ["kind": "idea", "id": 603]]
                ], empty: "")
            ]
        }

        /// Mockup §4's feed card: a heading, metrics, a toned list and an actions block (Chat stays on the hub's
        /// computer); the card's `actions` are the block's buttons, by their press address.
        static var roundupBlocks: [[String: Any]] {
            [
                ["type": "heading", "text": "Three threads need an answer", "level": 1],
                ["type": "metrics", "items": [
                    ["label": "to answer", "value": "3", "hint": ""],
                    ["label": "read only", "value": "11", "hint": ""],
                    ["label": "from new people", "value": "2", "hint": ""]
                ]],
                list(rows: [
                    ["title": "Contract renewal", "subtitle": "partner@example.com · Tue", "badge": ["text": "due Fri", "tone": "danger"],
                     "link": "", "actions": []],
                    ["title": "Invoice 2026-11 question", "subtitle": "billing@example.com · Mon",
                     "badge": ["text": "this week", "tone": "warning"], "link": "", "actions": []],
                    ["title": "Conference talk slot", "subtitle": "events@example.com · Mon", "badge": ["text": "FYI", "tone": "info"],
                     "link": "", "actions": []]
                ]),
                ["type": "actions", "actions": [
                    ["label": "Draft replies", "kind": "reply", "reply": "draft"],
                    ["label": "＋ Task", "kind": "target", "target": ["title": "Answer the contract renewal"]],
                    ["label": "Chat", "kind": "chat", "chat": "Help me answer these threads"]
                ]]
            ]
        }

        // MARK: Needs approval

        static func approvalCards(now: Date) -> [InboxCard] {
            [
                card(
                    slackProposal, approvalsID, .approvalNative, "Send a Slack message", source: "to #acme-release · ϟ Release notes · run #4",
                    at: now.addingTimeInterval(-1_800), waiting: 1, hash: "args-101",
                    approval: approval("send_slack_message", "Send a Slack message", "Release 2.0 is tagged; checklist in the thread.", "args-101",
                                       args: slackArgs("#acme-release", "Release 2.0 is tagged; checklist in the thread."))
                ),
                card(
                    replyProposal, approvalsID, .approvalNative, "Reply in #acme-release",
                    source: "Reply from Waiting for me · \(InboxText.thisIPhone)", at: now.addingTimeInterval(-900), waiting: 1,
                    hash: "args-102",
                    approval: approval(
                        "send_slack_message", "Reply in #acme-release", "Signing off now — docs link is the only open item…", "args-102",
                        args: slackArgs("#acme-release", "Signing off now — docs link is the only open item…"))
                ),
                card(
                    "a103", approvalsID, .approvalNative, "Create a Linear issue", source: "ϟ Triage", at: now.addingTimeInterval(-5_400),
                    waiting: 1, hash: "args-103",
                    approval: approval(
                        "create_linear_issue", "Create a Linear issue", "Checklist link broken on the release page", "args-103",
                        status: "failed", error: "the team was archived",
                        args: #"{"team": "ACME", "title": "Checklist link broken on the release page"}"#)
                ),
                card(
                    "r104", approvalsID, .reminder, "Answer colleague A about the budget", source: "Reminder", at: now.addingTimeInterval(-3_600),
                    waiting: 1, preview: "Answer colleague A about the budget", link: "https://example.com/acme/thread/budget",
                    refs: [ref(.reminder, 104, waits: true, title: "Answer colleague A about the budget", subtitle: "Reminder")]
                )
            ]
        }

        /// A proposal's approval block; `args` is the display text the shared card draws (mobile Inbox spec §12.1).
        static func approval(
            _ tool: String,
            _ title: String,
            _ summary: String,
            _ sha: String,
            status: String = "pending",
            error: String = "",
            args: String? = nil
        ) -> Approval {
            Approval(
                tool: tool, title: title, summary: summary, argsSHA256: sha, status: status, error: error, proposer: "assistant",
                reason: "", editOnMac: false, recipient: "", target: "", targetNote: "", targetUntil: "", superseded: false, disclosure: "",
                recipeText: "", diff: [], recipeClipped: false, argsDisplay: args, argsComplete: args != nil, external: true
            )
        }

        /// A Slack send's display args, its workspace chosen.
        static func slackArgs(_ channel: String, _ text: String) -> String {
            #"{"target": {"account_id": 1, "workspace": "acme", "channel_id": "C1", "label": ""# + channel + #""}, "text": ""#
                + text + #""}"#
        }

        // MARK: The owner's folders

        static func folderCards(now: Date) -> [InboxCard] {
            [
                card(
                    checklist, releaseID, .artifact, "Release checklist", source: "Release checklist", at: now.addingTimeInterval(-720),
                    living: true, unread: true, automation: CardAutomation(id: 7, name: "Release checklist", builtinID: "", runID: 31),
                    blocks: checklistBlocks, preview: "4 of 9 items green · 2 blockers"
                ),
                card(
                    "o207", releaseID, .artifact, "Changelog draft", source: "Changelog draft", at: now.addingTimeInterval(-3_000), unread: true,
                    automation: CardAutomation(id: 8, name: "Changelog draft", builtinID: "", runID: 4),
                    preview: "Twelve merged changes since 1.9; three need a note from the owner…",
                    body: "Twelve merged changes since 1.9; three need a note from the owner before the tag."
                ),
                card(
                    sprintBoard, blockersID, .artifact, "Sprint board", source: "Sprint board", at: now.addingTimeInterval(-180), living: true,
                    automation: CardAutomation(id: 9, name: "Sprint board", builtinID: "", runID: 88),
                    rawBlocks: #"{"blocks":[],"v":2}"#,
                    preview: "Sprint 47: 18 of 24 done.",
                    body: "Sprint 47: 18 of 24 done. Blocked: ACME-401 (waiting on design), ACME-415 (needs review)…"
                )
            ]
        }

        static let checklistColumns: [[String: Any]] = ["Item", "Owner", "State", "Since"].map { ["title": $0, "align": "leading"] }

        static let checklistRows: [[Any]] = [
            ["QA pass", "Colleague C", ["text": "green", "tone": "success"], "Mon"],
            ["Docs link", "Colleague C", ["text": "red", "tone": "danger"], "Tue"],
            ["Changelog", "You", ["text": "draft", "tone": "warning"], "Wed"]
        ]

        /// Mockup §4's living card: a heading, a short text, a four-column table (it scrolls), a person and a link.
        static var checklistBlocks: [[String: Any]] {
            [
                ["type": "heading", "text": "acme 2.0 — 4 of 9 green", "level": 1],
                ["type": "text", "markdown": "Two blockers left before the **2.0** tag."],
                ["type": "table", "title": "", "columns": checklistColumns, "rows": checklistRows],
                ["type": "person", "name": "Colleague C", "role": "QA lead", "lines": ["fixing the docs link"], "link": ""],
                ["type": "link", "title": "Release page", "url": "https://example.com/acme/releases/2.0", "subtitle": "example.com"]
            ]
        }

        /// A folder of reports for mockup §6's Didn't confirm and Older cards frames: `more` cards left on the hub,
        /// `moreWaiting` of them waiting (the folder record's `more_waiting`).
        static func reportsFeed(now: Date, more: Int, moreWaiting: Int = 0) -> Feed {
            let reports = folder(reportsID, .owner, "Reports", icon: "doc.text", parent: rootID, position: 4, count: 2)
            let monday = Calendar.current.date(byAdding: .day, value: -2, to: now) ?? now
            let cards = [
                card(
                    weeklyReport, reportsID, .artifact, "Weekly report for acme", source: "Report digest", at: monday,
                    automation: CardAutomation(id: 21, name: "Weekly report", builtinID: "", runID: 9), body: "Weekly report"
                ),
                card(
                    "o902", reportsID, .artifact, "Budget review", source: "Report digest", at: monday.addingTimeInterval(-11 * 86_400),
                    body: "Budget review"
                )
            ]
            return Feed(
                v: 1, builtAt: stamp(now), folders: [folders()[0], reports], cards: grouped(cards, now: now),
                more: more > 0 ? [FolderMore(folderID: reportsID, count: more, group: "", waiting: moreWaiting, waitingOlder: 0)] : nil
            )
        }

        // MARK: The Older fold (Home switches §8)

        /// How many Slack drafts older than 7 days the demo hub's limit cut from Needs approval.
        static let olderCut = 222

        /// The demo Inbox with Slack drafts left older than 7 days (mockup `state-phone-inbox-older.png`): the seven
        /// New rows of `feed(now:)` (Needs approval's four and Waiting for me's three, so the badge reads 7), twelve
        /// older drafts listed and `olderCut` more the hub's limit cut, so All's fold reads "Older than 7 days · 234".
        static func olderFoldFeed(now: Date) -> Feed {
            let channels = ["#release-acme", "#acme-support", "#acme-design"]
            let drafts = (0..<12).map { index in
                let channel = channels[index % channels.count]
                let text = "Weekly status for acme, part \(index + 1)."
                var card = card(
                    "a\(700 + index)", approvalsID, .approvalNative, "→ \(channel)", source: "to \(channel) · ϟ Weekly status",
                    at: now.addingTimeInterval(-Double(8 + index) * 86_400), waiting: 1, hash: "args-\(700 + index)",
                    approval: approval("send_slack_message", "Send a Slack message", text, "args-\(700 + index)", args: slackArgs(channel, text))
                )
                card.waitingOlder = 1
                return card
            }
            let older = drafts.count + olderCut
            let folders = folders().map { folder in
                guard folder.id == approvalsID else { return folder }
                var folder = folder
                folder.count += older
                folder.waiting += older
                folder.waitingOlder = older
                return folder
            }
            return Feed(
                v: 1, builtAt: stamp(now), folders: folders, cards: cards(now: now) + drafts,
                more: [FolderMore(folderID: approvalsID, count: olderCut, group: "", waiting: olderCut, waitingOlder: olderCut)]
            )
        }

        // MARK: Quiet start (quiet start spec §1.4, §1.5, §1.8; mockup screens 8 and 13)

        static let foldedCard = "legacy:folded"
        /// The demo clearing's moment (`fresh_start_at`).
        static let freshStartAt: Int64 = 1_798_000_000

        static func setup(_ state: String, freshStart: String = "none", at: Int64 = 0, error: String = "") -> FeedSetup {
            FeedSetup(state: state, freshStart: freshStart, freshStartAt: at, freshStartError: error, waiting: 0)
        }

        /// Waiting for me with one message waiting (mockup screens 8 and 13).
        static func oneWaitingCard(now: Date) -> InboxCard {
            let (who, text) = ("Colleague A in #release", "Can you look at the release review before noon?")
            return card(
                waitingForMe, rootID, .artifact, "Waiting for me", source: "Waiting for me", at: now.addingTimeInterval(-360),
                living: true, unread: true, pinned: true, waiting: 1,
                automation: CardAutomation(id: 1, name: "Waiting for me", builtinID: "waiting-for-me", runID: 0),
                blocks: [list(rows: [
                    ["title": who, "subtitle": text, "badge": ["text": "1 h", "tone": "neutral"], "link": "", "actions": [],
                     "ref": ["kind": "inbox_item", "id": 311]]
                ])],
                refs: [ref(.inboxItem, 311, waits: true, reply: true, link: "https://example.com/acme/thread/311", trigger: "mention",
                           title: who, subtitle: text)]
            )
        }

        /// Mockup screen 8: an Inbox that is not set up, with one approval and one message waiting. `freshStart` is
        /// the clearing's state ("none", "pending", "done").
        static func notSetUpFeed(now: Date, freshStart: String = "none", error: String = "") -> Feed {
            let text = "On it, the review is done before noon."
            let approval = card(
                "a111", approvalsID, .approvalNative, "Send a reply in #release", source: "to #release · \(InboxText.thisIPhone)",
                at: now.addingTimeInterval(-900), waiting: 1, hash: "args-111",
                approval: approval("send_slack_message", "Send a reply in #release", text, "args-111", args: slackArgs("#release", text))
            )
            return Feed(
                v: 1, builtAt: stamp(now),
                folders: [
                    folder(rootID, .root, "Inbox", parent: nil, position: 0, count: 1, waiting: 1),
                    folder(approvalsID, .approvals, "Needs approval", parent: rootID, position: 0, count: 1, waiting: 1)
                ],
                cards: [oneWaitingCard(now: now), approval],
                setup: setup("new", freshStart: freshStart, at: freshStart == "done" ? freshStartAt : 0, error: error)
            )
        }

        /// One item folded by the owner's rules, in `foldedFeed`. A type of its own, and the rows, refs and items
        /// built apart: CI's older Swift gives up on type-checking them as tuples inside one expression.
        private struct FoldedRow {
            let id: Int64
            let who: String
            let text: String
            let rule: String
            let trigger: String
            let at: Date

            init(index: Int, now: Date) {
                let reaction = index % 2 == 1
                let sender = ["B", "C", "D"][index % 3]
                id = Int64(800 + index)
                who = "Colleague \(sender) · #release"
                text = reaction ? "Reacted to your release summary" : "Done, the notes are in the release thread."
                rule = reaction ? "Reactions in #release" : "Thread replies in #release"
                trigger = reaction ? "reaction" : "thread_reply"
                at = now.addingTimeInterval(-Double(index + 1) * 1_800)
            }

            var facts: RefFacts {
                var facts = ref(
                    .inboxItem, id, waits: false, reply: true, link: "https://example.com/acme/thread/\(id)", trigger: trigger
                )
                facts.stamp = stamp(at)
                return facts
            }

            var item: LegacyItem {
                LegacyItem(
                    refKind: .inboxItem, id: id, title: text, subtitle: who, preview: "", stamp: stamp(at),
                    end: "", unread: false, high: false, stopped: false, done: false, date: "", rule: rule, older: false
                )
            }
        }

        /// Mockup screen 13: the Inbox after its clearing, set up, with one message waiting and `total` items folded
        /// by the owner's rules, `sent` of them as rows of the folded card (newest first, each with its rule's label).
        /// The card is shaped as Go sends it (`inboxfeed.foldedCard`, `inboxlegacy.Folded`): each item's title is its
        /// message's first line and its subtitle "who · where", the facts carry neither, and the document is a note.
        static func foldedFeed(now: Date, total: Int = 252, sent: Int = 2) -> Feed {
            let rows: [FoldedRow] = (0..<sent).map { FoldedRow(index: $0, now: now) }
            let refs: [RefFacts] = rows.map(\.facts)
            let items: [LegacyItem] = rows.map(\.item)
            let counted = "\(total) folded"
            var folded = card(
                foldedCard, rootID, .legacy, "Folded by your rules", source: "Mentions, DMs and replies", at: rows.first?.at ?? now,
                blocks: [["type": "text", "markdown": "\(counted) · Mentions, DMs and replies"]],
                preview: counted,
                refs: refs,
                legacy: LegacySection(
                    kind: .messages, items: items, attention: [], history: [], historyMore: false, dayTitle: ""
                )
            )
            folded.group = .folded
            return Feed(
                v: 1, builtAt: stamp(now),
                folders: [folder(rootID, .root, "Inbox", parent: nil, position: 0, count: 1, waiting: 1)],
                cards: [oneWaitingCard(now: now), folded],
                setup: setup("rules", freshStart: "done", at: freshStartAt), folded: total
            )
        }

        // MARK: Builders

        static func stamp(_ date: Date) -> String {
            date.ISO8601Format()
        }

        /// `cards` with Go's group: a card that does not wait is today's when its stamp falls on `now`'s day.
        static func grouped(_ cards: [InboxCard], now: Date) -> [InboxCard] {
            cards.map { card in
                var card = card
                if card.waiting == 0, let at = try? Date(card.stamp, strategy: .iso8601), Calendar.current.isDate(at, inSameDayAs: now) {
                    card.group = .today
                }
                return card
            }
        }

        static func folder(
            _ id: Int64, _ kind: FolderKind, _ title: String, icon: String = "", parent: Int64?, position: Int, count: Int, waiting: Int = 0
        ) -> Folder {
            Folder(
                id: id, kind: kind, slug: title.lowercased(), title: title, icon: icon, parentID: parent,
                position: position, hidden: false, ownHidden: false,
                count: count, waiting: waiting, waitingOlder: 0
            )
        }

        static func ref(
            _ kind: RefKind,
            _ id: Int64,
            waits: Bool,
            reply: Bool = false,
            link: String = "",
            trigger: String = "",
            ideaKind: String = "",
            ideaStatus: String = "",
            title: String = "",
            subtitle: String = ""
        ) -> RefFacts {
            RefFacts(
                kind: kind, id: id, open: true, waits: waits, reply: reply, replyWaiting: false, link: link, triggerType: trigger,
                custom: false, linkedTargetID: 0, ideaKind: ideaKind, ideaStatus: ideaStatus, title: title, subtitle: subtitle,
                stamp: "", older: false
            )
        }

        static func list(title: String = "", rows: [[String: Any]], empty: String = "Nothing here") -> [String: Any] {
            ["type": "list", "title": title, "empty": empty, "rows": rows]
        }

        static func document(_ blocks: [[String: Any]]) -> String {
            guard !blocks.isEmpty,
                  let data = try? JSONSerialization.data(withJSONObject: ["v": 1, "blocks": blocks], options: [.sortedKeys]) else { return "" }
            return String(bytes: data, encoding: .utf8) ?? ""
        }

        static func card(
            _ id: String,
            _ folder: Int64,
            _ kind: CardKind,
            _ title: String,
            source: String,
            at: Date,
            living: Bool = false,
            unread: Bool = false,
            pinned: Bool = false,
            waiting: Int = 0,
            automation: CardAutomation? = nil,
            blocks: [[String: Any]] = [],
            rawBlocks: String? = nil,
            preview: String = "",
            body: String = "",
            link: String = "",
            hash: String? = nil,
            actions: [CardAction] = [],
            refs: [RefFacts] = [],
            approval: Approval? = nil,
            legacy: LegacySection? = nil
        ) -> InboxCard {
            InboxCard(
                id: id, folderID: folder, cardKind: kind, title: title, sourceLine: source, preview: preview, stamp: stamp(at), living: living,
                unread: unread, priority: "medium", pinned: pinned, waiting: waiting, waitingOlder: 0, group: waiting > 0 ? .waiting : .earlier,
                automation: automation, blocks: rawBlocks ?? document(blocks), body: body,
                bodyClipped: false, link: link, contentHash: hash ?? "hash-\(id)", actions: actions, refFacts: refs, approval: approval,
                legacy: legacy
            )
        }
    }
}
