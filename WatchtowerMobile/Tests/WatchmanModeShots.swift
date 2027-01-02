import ChatWire
import SwiftUI
import WatchtowerDesign
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// The Watchman mode's session screens for the by-eye comparison with `docs/design/mockups/watchman-mode/` section 7
/// and `docs/design/mockups/watchman-chat-iphone/` (the session's screen, the chat and the chat over a keyboard).
/// Synthetic data only (`phone-watchman/` A, B, C, D and N: the list, the chat with messages, before the first one, an
/// ordinary session, a reached goal); the session is the demo's session 10 on target 430.
extension ScreenshotTourTests {
    func testTheWatchmanModeShots() async throws {
        guard let path = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_DIR"],
              ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_ONLY"] == "watchman-mode" else {
            throw XCTSkip("Only with make mobile-shots SHOTS_ONLY=watchman-mode")
        }
        let dir = URL(fileURLWithPath: path, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let (root, demo) = try makeDemoRoot()
        let host = ScreenshotHost(directory: dir, env: root.env, linking: root.linking)
        let env = root.env
        try await wakeDemoMac(demo, env: env)
        try await poll({ env.workbenchReplica.snapshot.sessions.contains { $0.id == 10 } }, "the demo session 10 arrived")
        let now = Date()

        let armed = Self.model(Self.record(now: now, armed: true))
        func screen(_ model: WatchmanSessionViewModel) -> some View {
            NavigationStack {
                SessionScreenContent(model: model, replica: env.workbenchReplica, store: env.store, requester: env.chatRequests)
            }
        }
        try await host.captureThree("watchman-mode-1-session", screen(armed))
        try await host.captureThree(
            "watchman-mode-a-list",
            NavigationStack { WorkbenchView(replica: env.workbenchReplica, writer: env.boardWriter, workbenchID: DemoSeed.acmeID) })
        try await host.captureThree(
            "watchman-mode-b-messages", Self.chat(try XCTUnwrap(armed.record), now: now, messages: Self.messages(now: now)))
        try await Self.captureWaiting(host, record: try XCTUnwrap(armed.record), now: now)
        try await Self.captureOverKeyboard(host, record: try XCTUnwrap(armed.record), now: now)
        try await host.captureThree("watchman-mode-c-first-open", Self.chat(try XCTUnwrap(armed.record), now: now, messages: []))
        try await host.captureThree("watchman-mode-d-ordinary", screen(Self.model(Self.record(now: now, armed: false))))
        let record = try XCTUnwrap(armed.record)
        let progress = try XCTUnwrap(record.progress)
        try await host.captureThree(
            "watchman-mode-2-progress", NavigationStack { WatchmanProgressView(record: record, progress: progress) { _ in } })
        try await Self.captureOtherGoalStates(host, now: now, screen: screen)
        let goal = try XCTUnwrap(record.goal)
        try await host.captureThree(
            "watchman-mode-3-task", NavigationStack { WatchmanTaskView(item: progress.items[1], criteria: goal.criteria) { _ in } })
        let criterion = try XCTUnwrap(armed.criterion(3))
        try await host.captureThree(
            "watchman-mode-4-criterion",
            NavigationStack { WatchmanCriterionView(number: criterion.number, criterion: criterion.criterion) })
        // Mockup 5: the shield menu, its entries drawn open under the button (a live menu cannot be rendered open).
        try await host.captureThree(
            "watchman-mode-5-menu",
            NavigationStack {
                List { WatchmanMenuItems(model: armed, open: { _ in }, editGoal: {}) }
                    .toolbar { ToolbarItem(placement: .topBarTrailing) { WatchmanMenu(model: armed, open: { _ in }, editGoal: {}) } }
                    .navigationTitle("#10")
                    .navigationBarTitleDisplayMode(.inline)
            })
        try await host.captureThree(
            "watchman-mode-4b-gone",
            NavigationStack { WatchmanDetailView(model: armed, feedback: Self.feedback(), route: .item(999), inChat: nil) { _ in } })
        // Mockup 1b on the phone: a decision with OK / Correct….
        let decision = try XCTUnwrap(goal.decisions.first)
        try await host.captureThree(
            "watchman-mode-1b-decision",
            NavigationStack { WatchmanDecisionView(decision: decision, feedback: Self.feedback()) {} })

        let idle = Self.model(Self.record(now: now, armed: false))
        idle.openHandOver(targetText: "")
        let form = try XCTUnwrap(idle.form)
        try await host.captureThree("watchman-mode-6-hand-over", WatchmanGoalSheet(model: idle, form: form, sessionID: 10))
        let unset = Self.model(Self.record(now: now, armed: false, merging: .notSet))
        unset.openHandOver(targetText: "")
        try await host.captureThree(
            "watchman-mode-6b-who-merges", WatchmanGoalSheet(model: unset, form: try XCTUnwrap(unset.form), sessionID: 10))
        let review = { (doc: WatchmanReviewDoc, stored: WatchmanReviewer?) in
            WatchmanReview(value: stored ?? .watchman, isProjectValue: stored != nil, preFill: doc == .plan ? .watchman : .me)
        }
        let firstHandOver = Self.model(Self.record(now: now, armed: false, merging: .notSet, reviews: WatchmanReviews(
            design: review(.design, nil), spec: review(.spec, nil), plan: review(.plan, nil), hint: "As on your other projects")))
        firstHandOver.openHandOver(targetText: "")
        try await host.captureThree(
            "watchman-mode-6c-who-approves",
            WatchmanGoalSheet(model: firstHandOver, form: try XCTUnwrap(firstHandOver.form), sessionID: 10))
        let later = Self.model(Self.record(now: now, armed: false, reviews: WatchmanReviews(
            design: review(.design, .me), spec: review(.spec, .me), plan: review(.plan, .watchman), hint: "")))
        later.openHandOver(targetText: "")
        try await host.captureThree(
            "watchman-mode-6d-approvals-line", WatchmanGoalSheet(model: later, form: try XCTUnwrap(later.form), sessionID: 10))

        let reached = Self.model(Self.record(now: now, armed: false, reachedAt: now))
        try await host.captureThree("watchman-mode-7-reached", screen(reached))
        try await captureGoalFold(host, demo: demo, env: env)
    }

    /// `docs/design/mockups/watchman-sub-sessions/` 3a, 3b and 3c: one goal with two other sessions, folded, open, and one of them opened. Last:
    /// it gives back the demo's own Watchman sessions.
    private func captureGoalFold(_ host: ScreenshotHost, demo: DemoHub, env: AppEnvironment) async throws {
        func json(_ id: Int64, _ extra: [String: Any]) -> [String: Any] {
            ["session_id": id, "target_id": 430, "armed": true, "umbrella_session_id": 0,
             "goal": ["target_id": 430, "text": "Quiet start is ready to merge", "revision": 1, "criteria": [[String: Any]]()]]
                .merging(extra) { $1 }
        }
        let records: [(Int64, [String: Any])] = [
            (10, json(10, ["progress": ["met": 0, "total": 0, "merged": 7, "tasks": 10, "items": [], "timeline": []]])),
            (24, json(24, ["umbrella_session_id": 10])),
            (14, json(14, ["umbrella_session_id": 10, "waits_for_owner": true])),
            (25, ["session_id": Int64(25), "target_id": 445, "armed": false, "umbrella_session_id": 0])
        ]
        let sealing = DemoSeed.hubTransport(inner: demo.transport, seq: DemoSeed.hubSeq(defaults: demo.defaults, now: Date()))
        try await sealing.save(try records.map { try DemoSeed.record(kind: .watchmanSession, id: $0, json: $1, modifiedAt: Date()) })
        _ = await env.refresh(.pull)
        try await poll(
            { env.workbenchReplica.snapshot.watchmanSessions.filter { $0.umbrellaSessionID == 10 }.count == 2 }, "the goal's sessions")
        let list = NavigationStack { WorkbenchView(replica: env.workbenchReplica, writer: env.boardWriter, workbenchID: DemoSeed.acmeID) }
        try await host.captureThree("watchman-mode-sub-3a-folded", list, narrowScroll: 400)
        env.watchmanFolds.toggle(goalTarget: 430, hubID: env.activeHubID)
        try await host.captureThree("watchman-mode-sub-3b-open", list, narrowScroll: 400)
        // 3c: one of the other sessions, as its own workchat.
        try await host.captureThree("watchman-mode-sub-3c-workchat", NavigationStack {
            SessionScreen(replica: env.workbenchReplica, sessionID: 24, store: env.store, requester: env.chatRequests)
        })
    }

    /// The chat while a check runs: a message of this phone and one of another wait, an older one was only read.
    private static func captureWaiting(_ host: ScreenshotHost, record: WatchmanSession, now: Date) async throws {
        let taken = [
            TuneFeed.Taken(turnID: "hub-a", text: "Also fix the header of the report", createdAt: now, startedBy: "phone", error: ""),
            TuneFeed.Taken(turnID: "hub-b", text: "And the footer", createdAt: now, startedBy: "other", error: "")
        ]
        try await host.captureThree(
            "watchman-mode-f-waiting", chat(record, now: now, messages: messages(now: now, late: true), taken: taken))
    }

    /// The chat in what the keyboard leaves of the two smallest phones.
    private static func captureOverKeyboard(_ host: ScreenshotHost, record: WatchmanSession, now: Date) async throws {
        for (name, size) in [("375", CGSize(width: 375, height: 667 - 260)), ("320", CGSize(width: 320, height: 568 - 253))] {
            let chat = chat(record, now: now, messages: messages(now: now))
            try await host.capture("watchman-mode-b-keyboard-\(name)", ZStack(alignment: .top) {
                Color(.secondarySystemBackground).ignoresSafeArea()
                chat.frame(width: size.width, height: size.height)
            })
        }
    }

    /// The watchman-manager mockup's other states of the panel and of Progress.
    private static func captureOtherGoalStates(
        _ host: ScreenshotHost, now: Date, screen: (WatchmanSessionViewModel) -> some View
    ) async throws {
        for (name, state) in [("held", GoalState.held), ("no-tasks", .noTasks)] {
            let record = record(now: now, armed: true, state: state)
            try await host.captureThree("watchman-mode-1-\(name)", screen(model(record)))
            let progress = try XCTUnwrap(record.progress)
            try await host.captureThree(
                "watchman-mode-2-\(name)", NavigationStack { WatchmanProgressView(record: record, progress: progress) { _ in } })
        }
    }

    /// The Watchman chat's pane over a chat served by hand: the demo's hub has none.
    private static func chat(
        _ record: WatchmanSession, now: Date, messages: [ChatFeed.Message], taken: [TuneFeed.Taken] = []
    ) -> some View {
        let chats = ChatsCenter(sender: ChatSender { _, _, _ in "tour" })
        chats.taken.deviceID = "phone"
        var snapshot = ChatsSnapshot()
        snapshot.tuneFeeds[4] = TuneFeed(
            feed: ChatFeed(conversation: .init(id: 4, title: "Watchman"), messages: messages), running: !taken.isEmpty,
            stoppable: false, turnID: nil, startedBy: nil, proposals: [], notice: nil, more: false, taken: taken,
            checking: !taken.isEmpty)
        chats.apply(snapshot)
        let session = chats.watchmanChat(sessionID: 10, targetID: 430, deviceID: "phone")
        session.conversation.adopt(4)
        if !messages.isEmpty { session.composer.draft = "Then start the menu items" }
        let inbox = InboxCenter(transport: FakeInboxHub().transport)
        let shot = InboxTuneShot(
            gate: ChatFixture.inputs(grant: ChatFixture.grant(chat: true, device: "phone")),
            inbox: InboxInputs(capability: "on", hubName: "Acme Mac", grants: .all, now: now))
        return NavigationStack {
            WatchmanChatView.pane(
                session, key: .init(record), chats: chats, inbox: inbox, shot: shot,
                messageFrame: WatchmanMessage.frame(record: record, feedback: feedback()),
                intro: AnyView(WatchmanChatIntro())
            ) {
                WatchmanGoalLine(goal: record.goal?.text ?? "", canEdit: true) {}
            }
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .principal) {
                    WatchmanTitleMenu(chat: session) {
                        WatchmanScreenTitle(session: 10, title: "Session report", since: record.since)
                    }
                }
            }
        }
    }

    private static func messages(now: Date, late: Bool = false) -> [ChatFeed.Message] {
        let at = { (minutes: Double) in now.addingTimeInterval(-minutes * 60) }
        return [
            .init(id: 9000, role: "assistant",
                  text: "Review round 3 of \u{201C}Atomic apply\u{201D}: a broken file still overwrites settings. I sent it back.",
                  createdAt: at(38)),
            .init(id: 9001, role: "assistant", text: "Kept the old file reader: older files must still import.", createdAt: at(32)),
            .init(id: 9002, role: "user", text: "Can the guide page go in parallel?", createdAt: at(12), readOnly: late),
            .init(id: 9003, role: "assistant", text: "Yes, starting it now in #11.", createdAt: at(11))
        ]
    }

    private static func model(_ record: WatchmanSession) -> WatchmanSessionViewModel {
        let model = WatchmanSessionViewModel(
            sessionID: record.sessionID,
            link: .init(send: { _, _, _, _ in }, dismiss: { _ in }, withdraw: { _ in }, sendError: { _ in "" }, undelivered: { "" }),
            now: { Date() },
            wait: { _ in try await sleepUntilCancelled() })
        model.receive(agent: .claudeCode)
        model.receive(record: record)
        return model
    }

    private static func feedback() -> WatchmanFeedbackModel {
        WatchmanFeedbackModel(link: .init(send: { _, _, _, _ in }, dismiss: { _ in }, sendError: { _ in "" }, undelivered: { "" }))
    }

    private enum GoalState { case running, held, noTasks }

    private static func progress(
        _ state: GoalState,
        criteria: [WatchmanSession.Criterion],
        items: [WatchmanProgress.Item],
        timeline: [WatchmanProgress.Event],
        reached: Bool
    ) -> WatchmanProgress {
        let met = criteria.filter { $0.verdict == .met }.count
        switch state {
        case .running:
            return WatchmanProgress(
                met: met, total: criteria.count, merged: reached ? items.count : 1, tasks: items.count, items: items, timeline: timeline,
                criteria: [
                    .init(id: 1, tasks: 1, merged: 1, judgedAfterMerge: true), .init(id: 2, tasks: 1, merged: 1, judgedAfterMerge: true),
                    .init(id: 3, tasks: 1, waitsFor: [435]), .init(id: 4, tasks: 2, waitsFor: [438, 436]), .init(id: 5, uncheckable: true)
                ],
                elsewhere: [.init(targetID: 451, title: "Import from the old app", openLeaves: 3, clean: true)])
        case .held:
            let merged = items.map { WatchmanProgress.Item(targetID: $0.targetID, title: $0.title, stage: .merged) }
            return WatchmanProgress(
                met: met, total: criteria.count, merged: merged.count, tasks: merged.count, items: merged, timeline: timeline,
                criteria: criteria.map { .init(id: $0.id, uncheckable: $0.verdict != .met) }, heldByRewrite: true)
        case .noTasks:
            return WatchmanProgress(met: met, total: criteria.count, merged: 0, tasks: 0, criteria: criteria.map { .init(id: $0.id) })
        }
    }

    private static func record(
        now: Date,
        armed: Bool,
        state: GoalState = .running,
        merging: WatchmanSession.Merging = .stored(.umbrella),
        reviews: WatchmanReviews? = nil,
        reachedAt: Date? = nil
    ) -> WatchmanSession {
        let at = { (minutes: Double) in now.addingTimeInterval(-minutes * 60) }
        let verdicts: [(String, WatchmanSession.Verdict, String)] = [
            ("Export writes one file", .met, "TestExportOneFile passes."),
            ("Older files still import", .met, "TestImportV1 passes."),
            ("A broken file never overwrites current settings", .notMet, "Review round 3: the importer writes before it validates."),
            ("Menu has Export / Import", .open, ""),
            ("Guide explains the file", .open, "")
        ]
        let criteria = verdicts.enumerated().map { index, entry in
            let verdict: WatchmanSession.Verdict = switch state {
            case .running: reachedAt == nil ? entry.1 : .met
            case .held: index == verdicts.count - 1 ? .open : .met
            case .noTasks: .open
            }
            return WatchmanSession.Criterion(
                id: Int64(index + 1), text: entry.0, verdict: verdict, why: entry.2,
                evidence: entry.1 == .notMet ? [.init(kind: "test", ref: "TestImportBrokenFile", label: "TestImportBrokenFile — fails")] : [],
                history: entry.1 == .notMet ? [
                    .init(at: at(38), verdict: .notMet, why: "Review round 3: the importer writes before it validates.", by: "judge"),
                    .init(at: at(390), verdict: .open, by: "owner_edit", draftedFrom: 318)
                ] : [])
        }
        let items: [WatchmanProgress.Item] = [
            .init(targetID: 431, title: "Settings file format", stage: .merged, changedAt: at(240)),
            .init(targetID: 435, title: "Atomic apply", stage: .code, now: "Fixing the importer: validate the whole file before writing.",
                  changedAt: at(32), sessionID: 10,
                  rounds: [.init(start: at(150), end: at(140), sentBack: true), .init(start: at(100), end: at(90), sentBack: true),
                           .init(start: at(40), end: at(38), sentBack: true)],
                  serves: [3],
                  changes: .init(pr: 42, prState: "OPEN", branch: "feature/atomic-apply", additions: 212, deletions: 38,
                                 commits: ["a1b2c3d", "e4f5a6b", "c7d8e9f"]),
                  line: .init(messageID: 77, sessionID: 10, state: "queued", reason: "agent_busy", queuedAt: at(9))),
            .init(targetID: 437, title: "Guide page", stage: .code, now: "Writing the page", changedAt: at(10), sessionID: 11,
                  nowSince: at(4)),
            .init(targetID: 439, title: "Read older files", stage: .review, changedAt: at(12), sessionID: 12,
                  rounds: [.init(start: at(12))]),
            .init(targetID: 438, title: "Import sheet", stage: .plan),
            .init(targetID: 436, title: "Menu items", stage: .plan, blocked: true)
        ]
        let timeline: [WatchmanProgress.Event] = [
            .init(at: at(20), kind: "status", text: "#11 started task 437", ref: "target:437"),
            .init(at: at(32), kind: "watchman", text: "Kept the v1 settings reader", ref: "item:12"),
            .init(at: at(38), kind: "status", text: "Task 435 round 3 sent back", ref: "target:435"),
            .init(at: at(130), kind: "criterion", text: "Criterion 2 met", ref: "criterion:2")
        ]
        return WatchmanSession(
            sessionID: 10, targetID: 430, armed: armed, since: armed ? at(385) : nil,
            goal: .init(targetID: 430, text: "Users can export and re-import all app settings as one file", revision: 3,
                        reachedAt: reachedAt, criteria: criteria, draftedFrom: 318,
                        decisions: [.init(itemID: 12, messageID: 9001, sessionID: 10, question: "Keep the v1 settings reader?",
                                          choice: "Keep it: older files still import.", decidedAt: at(32))]),
            merging: merging, reviews: reviews,
            progress: progress(state, criteria: criteria, items: items, timeline: timeline, reached: reachedAt != nil),
            journal: timeline.filter { $0.kind == "watchman" })
    }
}
