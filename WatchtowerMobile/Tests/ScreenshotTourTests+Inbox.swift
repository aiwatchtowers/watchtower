import ChatWire
import SwiftUI
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Inbox's frames of the tour (mobile Inbox mockups §1–§6; quiet start mockup screens 8 and 13, "Q"): one named
/// shot per mockup frame, light and dark.
/// `DemoTourTests.testEveryInboxMockupFrameHasAShot` pins the list.
enum InboxTourFrames {
    /// Mockup §, frame → shot.
    static let all: [(frame: String, slug: String)] = [
        ("1 Root — dark / light", "inbox-root"),
        ("1 Owner folder (pushed)", "inbox-owner-folder"),
        ("2 List + one row swiped", "inbox-waiting-swiped"),
        ("2 Busy row + failed row with Retry", "inbox-row-busy-failed"),
        ("2c Row detail", "inbox-row-detail"),
        ("2d Reply… sheet", "inbox-reply-sheet"),
        ("3 Needs approval", "inbox-approvals"),
        ("3 Approve — sending, then changed on the Mac", "inbox-approve-changed"),
        ("4 Feed card", "inbox-artifact"),
        ("4 Living card with a table", "inbox-artifact-table"),
        ("4 Card ⋯ menu (Run Now)", "inbox-card-menu"),
        ("4 Unsupported / unreadable card", "inbox-card-unsupported"),
        ("5 Morning brief", "inbox-legacy-brief"),
        ("5 Track my threads", "inbox-legacy-tracks"),
        ("5 Idea finder", "inbox-legacy-ideas"),
        ("6 Loading", "inbox-loading"),
        ("6 Empty", "inbox-empty"),
        ("6 Empty folder", "inbox-empty-folder"),
        ("6 Mac away + queued and not delivered", "inbox-mac-away"),
        ("6 Old Mac", "inbox-too-old"),
        ("6 Organization policy", "inbox-policy"),
        ("6 Didn't confirm", "inbox-didnt-confirm"),
        ("6 Older cards on the Mac", "inbox-older-cards"),
        ("R5 List swipes — Reply, Later", "inbox-list-swiped"),
        ("R5 List presses — going, refused", "inbox-list-pressed"),
        ("R5 Brief History", "inbox-brief-history"),
        ("R5 Past brief day", "inbox-brief-day"),
        ("C1 Tune sheet", "inbox-tune-sheet"),
        ("C1 Tune sheet above its newest end", "inbox-tune-scrolled-back"),
        ("C1 Watchman chat above its newest end", "inbox-watchman-scrolled-back"),
        ("Q8 Not set up — the setup line below what waits", "inbox-setup-line"),
        ("Q13 After the clearing — its line, and the folded group open", "inbox-fresh-start-folded"),
        ("Short brief 6 — three lines", "inbox-short-brief"),
        ("Short brief 6 — a target open in place", "inbox-short-brief-target"),
        ("Short brief 6 — no lines, something waits", "inbox-short-brief-waiting"),
        ("Short brief 4 — no lines, the full brief open", "inbox-short-brief-rest-open")
    ]
}

extension ScreenshotTourTests {
    /// One Inbox frame: the tab over its own center and inputs, at `path`; or a view on its own (the Reply… sheet).
    struct InboxFrame {
        var shot: InboxShot
        var path: [InboxRoute] = []
        var alone: AnyView?
        /// The Inbox's state message (or the end of its list) sits under Now's parts on the root: the frame is drawn
        /// scrolled to it.
        var showsStateMessage = false
        /// A chat drawn scrolled above its newest end.
        var scrolledBack = false
    }

    /// Every Inbox frame in the full app (the tab bar with its badge), light and dark; the Reply… sheet on its own.
    /// The Mac-away frame goes last, after `fallAsleep` made the demo Mac asleep, so its chip reads it.
    func captureInbox(host: ScreenshotHost, fallAsleep: () async throws -> Void) async throws -> [ScreenshotHost.IndexRow] {
        let env = host.env
        let now = Date()
        let away = "inbox-mac-away"
        var rows: [String: ScreenshotHost.IndexRow] = [:]
        for (frame, slug) in InboxTourFrames.all.sorted(by: { ($0.slug == away ? 1 : 0) < ($1.slug == away ? 1 : 0) }) {
            if slug == away { try await fallAsleep() }
            var made = Self.inboxFrame(slug, now: now)
            if slug == away, let asOf = env.macReachability(now: now).asOf {
                // "as of" agrees with the chip's last seen.
                made.shot.inputs.macAway = asOf
            }
            if let alone = made.alone {
                try await host.capture(slug, alone, scrolledBack: made.scrolledBack)
            } else {
                env.navigation.tab = .inbox
                env.navigation.inboxPath = NavigationPath(made.path)
                try await host.capture(
                    slug, RootTabView(inboxShot: made.shot), settle: .milliseconds(1_500), startsAtEnd: made.showsStateMessage
                )
            }
            rows[slug] = ScreenshotHost.IndexRow(
                number: slug, view: "InboxTabView", source: "Features/Inbox/", reached: "mockup §\(frame), light/dark"
            )
        }
        env.navigation.inboxPath = NavigationPath()
        return InboxTourFrames.all.compactMap { rows[$0.slug] }
    }

    /// The demo feed with `brief` as today's brief.
    private static func showBrief(_ brief: InboxCard, in center: InboxCenter, now: Date) {
        var feed = DemoSeed.Inbox.feed(now: now)
        feed.cards = feed.cards.map { $0.id == brief.id ? brief : $0 }
        center.showForTour(feed: feed, briefDays: DemoSeed.Inbox.briefDays(now: now))
    }

    // swiftlint:disable:next cyclomatic_complexity function_body_length
    static func inboxFrame(_ slug: String, now: Date) -> InboxFrame {
        typealias Seed = DemoSeed.Inbox
        let center = InboxCenter.detached()
        center.showForTour(feed: Seed.feed(now: now), briefDays: Seed.briefDays(now: now))
        var frame = InboxFrame(shot: InboxShot(
            center: center, inputs: InboxInputs(capability: "on", hubName: DemoSeed.macName, grants: .all, now: now)
        ))
        let waiting = Seed.waitingForMe
        let ping = "inbox_item:301"
        let quick = "inbox_item:302"
        switch slug {
        case "inbox-owner-folder":
            frame.path = [.folder(Seed.releaseID)]
        case "inbox-waiting-swiped":
            frame.path = [.card(waiting)]
            frame.shot.revealed = [quick: .trailing]
        case "inbox-row-busy-failed":
            frame.path = [.card(waiting)]
            let done = ActRequest(
                requestID: "r1", target: waiting, verb: .ref, params: ActParams(refKind: .inboxItem, refID: 301, refVerb: .resolve))
            let snooze = ActRequest(
                requestID: "r2", target: waiting, verb: .ref, params: ActParams(refKind: .inboxItem, refID: 302, refVerb: .snooze))
            center.showForTour(feed: Seed.feed(now: now), rows: [
                ping: .busy(done),
                quick: .refused("Couldn't snooze: the item was already closed on the Mac.", .resend(snooze, dismiss: nil))
            ])
        case "inbox-row-detail":
            frame.path = [.card(waiting), .row(cardID: waiting, row: ping)]
        case "inbox-reply-sheet":
            let card = Seed.feed(now: now).cards.first { $0.id == waiting }
            let model = card.map { InboxCardModel(card: $0, platform: .phone, grants: .all, blocksReadable: true, now: now) }
            if let row = model?.refRows.first {
                frame.alone = AnyView(InboxReplySheet(
                    center: center, cardID: waiting, row: row,
                    text: "Signing off now — docs link is the only open item, fine to tag after colleague C's fix."
                ))
            }
        case "inbox-approvals":
            frame.path = [.folder(Seed.approvalsID)]
        case "inbox-approve-changed":
            // Needs approval's list, then the proposal opened: its decision card says it changed on the Mac.
            frame.path = [.folder(Seed.approvalsID), .card(Seed.replyProposal)]
            let feed = Seed.feed(now: now)
            if let slack = feed.cards.first(where: { $0.id == Seed.slackProposal }),
               let reply = feed.cards.first(where: { $0.id == Seed.replyProposal }) {
                let sending = ActRequest(requestID: "r3", target: slack.id, verb: .approval, params: ActParams(approvalVerb: .approve))
                let changed = ActRequest(requestID: "r4", target: reply.id, verb: .approval, params: ActParams(approvalVerb: .approve))
                center.showForTour(feed: feed, rows: [
                    slack.id: .busy(sending),
                    reply.id: .refused("This proposal changed on the Mac — look again before approving.", .resend(changed, dismiss: nil))
                ])
            }
        case "inbox-artifact":
            frame.path = [.card(Seed.roundup)]
        case "inbox-artifact-table":
            frame.path = [.folder(Seed.releaseID), .card(Seed.checklist)]
        case "inbox-card-menu":
            frame.path = [.card(Seed.roundup)]
            frame.shot.showsCardMenu = true
        case "inbox-card-unsupported":
            frame.path = [.folder(Seed.blockersID), .card(Seed.sprintBoard)]
        case "inbox-legacy-brief":
            // From a tower without the short brief.
            showBrief(Seed.legacyBrief(now: now), in: center, now: now)
            frame.path = [.card(Seed.brief)]
        case "inbox-short-brief":
            frame.path = [.card(Seed.brief)]
        case "inbox-short-brief-target":
            center.briefFolds[Seed.brief, default: InboxBriefFolds()].toggle(line: "target:431")
            frame.path = [.card(Seed.brief)]
        case "inbox-short-brief-waiting":
            let short = ShortBrief(lines: [], waiting: 3, sentence: .nothingDue, restOpen: false)
            showBrief(Seed.legacyBrief(now: now, short: short, dayTitle: "Nothing due today"), in: center, now: now)
            frame.path = [.card(Seed.brief)]
        case "inbox-short-brief-rest-open":
            let short = ShortBrief(lines: [], waiting: 0, sentence: .unknown(""), restOpen: true)
            showBrief(Seed.legacyBrief(now: now, short: short, dayTitle: "2 meetings · 1 urgent"), in: center, now: now)
            frame.path = [.card(Seed.brief)]
        case "inbox-legacy-tracks":
            frame.path = [.card(Seed.tracks)]
        case "inbox-legacy-ideas":
            frame.path = [.card(Seed.ideas)]
        case "inbox-loading":
            center.showForTour(feed: nil)
            frame.showsStateMessage = true
        case "inbox-empty":
            let root = Seed.folder(Seed.rootID, .root, "Inbox", parent: nil, position: 0, count: 0)
            center.showForTour(feed: Feed(v: 1, builtAt: "", folders: [root], cards: []))
            frame.showsStateMessage = true
        case "inbox-empty-folder":
            frame.path = [.folder(Seed.teamID)]
        case "inbox-mac-away":
            frame.shot.inputs.macAway = now.addingTimeInterval(-2_400)
            center.showForTour(
                feed: Seed.feed(now: now),
                outbox: InboxOutboxModel(
                    waitingTitle: InboxPhoneText.waitingToSend(2),
                    waitingLine: InboxPhoneText.appliesWhenAwake(verbs: [InboxText.done, InboxText.approve], hub: DemoSeed.macName),
                    undeliveredTitle: InboxPhoneText.notDeliveredCount(1)
                )
            )
        case "inbox-too-old":
            frame.shot.inputs.capability = nil
            frame.showsStateMessage = true
        case "inbox-policy":
            frame.shot.inputs.capability = InboxTabState.policyOffCapability
            frame.showsStateMessage = true
        case "inbox-didnt-confirm":
            let feed = Seed.reportsFeed(now: now, more: 0)
            frame.path = [.folder(Seed.reportsID)]
            if let report = feed.cards.first(where: { $0.id == Seed.weeklyReport }) {
                center.showForTour(feed: feed, rows: [report.id: .unknown])
            }
        case "inbox-older-cards":
            frame.path = [.folder(Seed.reportsID)]
            center.showForTour(feed: Seed.reportsFeed(now: now, more: 42))
        case "inbox-list-swiped":
            // Inbox redesign mockup final.html §5 "Swipe": a thread row's Reply (right) and another's Later (left).
            frame.shot.revealed = ["\(waiting)#\(ping)": .leading, "\(waiting)#\(quick)": .trailing]
        case "inbox-list-pressed":
            let snooze = ActRequest(
                requestID: "r5", target: waiting, verb: .ref, params: ActParams(refKind: .inboxItem, refID: 301, refVerb: .snooze))
            let done = ActRequest(requestID: "r6", target: "r104", verb: .ref, params: ActParams(refKind: .reminder, refID: 104, refVerb: .done))
            center.showForTour(feed: Seed.feed(now: now), rows: [
                ping: .busy(snooze),
                "reminder:104": .refused("Couldn't mark it done: the reminder was already closed on the Mac.", .resend(done, dismiss: nil))
            ])
        case "inbox-brief-history":
            frame.path = [.card(Seed.brief)]
            frame.shot.scrollsToHistory = true
        case "inbox-tune-sheet":
            frame.alone = AnyView(tuneSheet(inbox: center, inputs: frame.shot.inputs))
        case "inbox-tune-scrolled-back":
            frame.alone = AnyView(tuneSheet(inbox: center, inputs: frame.shot.inputs, earlier: longMessages(now: now)))
            frame.scrolledBack = true
        case "inbox-watchman-scrolled-back":
            frame.alone = AnyView(watchmanChat(inbox: center, inputs: frame.shot.inputs))
            frame.scrolledBack = true
        case "inbox-setup-line":
            // Quiet start mockup screen 8: the approval and the waiting message, then the line that points to the Mac.
            center.showForTour(feed: Seed.notSetUpFeed(now: now))
            frame.showsStateMessage = true
        case "inbox-fresh-start-folded":
            // Screen 13: the clearing's line on top, and "Folded by your rules" open down to "250 more on your Mac".
            center.showForTour(feed: Seed.foldedFeed(now: now))
            center.listFoldedOpen = true
            frame.showsStateMessage = true
        case "inbox-brief-day":
            let day = Seed.briefHistory(now: now)[0].date
            frame.path = [.card(Seed.brief), .briefDay(day)]
        default:
            break
        }
        return frame
    }
}

extension ScreenshotTourTests {
    /// The Tune sheet over a tour center: a remembered rule, a reply that proposed a route, its Needs approval card
    /// and a proposal the Mac already decided, under the `earlier` messages.
    @MainActor
    static func tuneSheet(inbox: InboxCenter, inputs: InboxInputs, earlier: [ChatFeed.Message] = []) -> InboxTuneSheet {
        let chats = ChatsCenter(sender: ChatSender { _, _, _ in "tour" })
        let at = inputs.now
        let remember = ChatPart(
            kind: ChatPartKind.rememberMark, payload: .object(["rule": .string("keep replies short"), "outcome": .string("added")]),
            fallback: ChatPartFallback(text: "Remembered for all chats: keep replies short")
        )
        let owner = "remember: keep replies short. Why is the release thread in Needs reply?"
        let messages = earlier + [
            ChatFeed.Message(id: 101, role: "user", text: owner, createdAt: at.addingTimeInterval(-120), parts: [
                ChatPart(kind: ChatPartKind.text, payload: .object(["text": .string(owner)]), fallback: ChatPartFallback(text: owner)),
                remember
            ]),
            ChatFeed.Message(id: 102, role: "assistant", text: "It mentions you twice. I proposed a rule that files bot posts there under Release.",
                             createdAt: at.addingTimeInterval(-90))
        ]
        let tune = TuneFeed(
            feed: ChatFeed(conversation: .init(id: 3, title: "Tune"), messages: messages), running: false, stoppable: false,
            turnID: nil, startedBy: nil,
            proposals: [
                TuneFeed.Proposal(actionID: 90, tool: "propose_inbox_route", status: "applied", messageID: 102),
                TuneFeed.Proposal(actionID: 101, tool: "propose_inbox_route", status: "pending", messageID: 102)
            ],
            notice: nil, more: false
        )
        var snapshot = ChatsSnapshot()
        snapshot.tuneFeeds[3] = tune
        chats.apply(snapshot)
        let session = chats.tuneSession(folderID: DemoSeed.Inbox.rootID, deviceID: "phone")
        session.conversation.adopt(3)
        return InboxTuneSheet(session: session, chats: chats, inbox: inbox, shot: InboxTuneShot(gate: tuneGate(at: at), inbox: inputs))
    }

    /// A session's Watchman chat (`WatchmanChatView.pane`), without its status card.
    @MainActor
    static func watchmanChat(inbox: InboxCenter, inputs: InboxInputs) -> some View {
        let chats = ChatsCenter(sender: ChatSender { _, _, _ in "tour" })
        var snapshot = ChatsSnapshot()
        snapshot.tuneFeeds[4] = TuneFeed(
            feed: ChatFeed(conversation: .init(id: 4, title: "Goal"), messages: longMessages(now: inputs.now)), running: false,
            stoppable: false, turnID: nil, startedBy: nil, proposals: [], notice: nil, more: false
        )
        chats.apply(snapshot)
        let session = chats.watchmanChat(sessionID: 412, targetID: 318, deviceID: "phone")
        session.conversation.adopt(4)
        let pane = TuneChatPane(session: session, chats: chats, inbox: inbox,
                                shot: InboxTuneShot(gate: tuneGate(at: inputs.now), inbox: inputs), takesFiles: true) { EmptyView() }
        return NavigationStack {
            pane.navigationTitle("Watchman").navigationBarTitleDisplayMode(.inline)
        }
    }

    /// A connected Mac that serves the chats, and a phone allowed to chat.
    private static func tuneGate(at: Date) -> ChatsGateInputs {
        ChatsGateInputs(
            heartbeat: HeartbeatPayload(
                updatedAt: at, appVersion: "1.0", hubID: "hub", macName: DemoSeed.macName, flavor: .default, lastPublishAt: nil,
                lastRelayAt: nil, relayBacklog: 0, accounts: [], enabledAt: at, ownerUser: "", sharing: .none, hubKind: nil,
                capabilities: HeartbeatCapabilities(chat: "on", inboxTune: "on")
            ),
            route: .hostedRelay(macDeviceID: "mac"),
            grant: DeviceGrant(deviceID: "phone", hubID: "hub", name: "iPhone", scope: .private, linked: true, typingAllowed: false,
                               startSessionsAllowed: false, chatAllowed: true),
            refusal: nil, list: nil, mac: .online
        )
    }
}

// MARK: - A chat above its newest end

extension ScreenshotTourTests {
    /// Twenty messages, for a feed scrolled above its newest end; ids from 1.
    static func longMessages(now: Date) -> [ChatFeed.Message] {
        (Int64(1)...20).map { id in
            let asks = !id.isMultiple(of: 2)
            let text = asks ? "What is still open in week \(id) of the plan?"
                : "Two items are open: the SSO deadline and the export API. Both have an owner, and neither blocks the release."
            return ChatFeed.Message(id: id, role: asks ? "user" : "assistant", text: text,
                                    createdAt: now.addingTimeInterval(Double(id - 21) * 60))
        }
    }

    static func longChat(now: Date) -> ChatFeed {
        ChatFeed(conversation: .init(id: DemoSeed.Chat.Feeds.roadmap, title: "Q3 roadmap summary"), messages: longMessages(now: now))
    }
}
