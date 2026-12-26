import Foundation

package enum WorkbenchNoticeKind: String, Codable, Sendable {
    case agentAsks
    /// The agent filed an owner ask (spec 2026-10-03 Part 8).
    case askOpened
    case targetDone
    /// A blocked task started to need the owner (#1397).
    case taskNeedsYou
    /// A write the agent proposed from the workbench terminal that only the
    /// owner can approve (a Slack send, DEV-06) — the card is in the Inbox.
    case actionAwaitsApproval
}

package struct WorkbenchNotice: Equatable, Sendable {
    package let kind: WorkbenchNoticeKind
    package let projectID: Int64
    package let title: String
    package let body: String
    package let route: WorkbenchRoute
    /// Stable per event, so a re-post replaces instead of stacking.
    package let identifier: String
}

/// Which project events become owner notifications (spec §6.5). Pure: the
/// center feeds it the previous and current snapshot of each project; no
/// clock, no I/O.
package enum WorkbenchNotificationPolicy {
    package static let coalesceThreshold = 3

    package struct Question: Codable, Equatable, Sendable {
        package let id: Int64
        package let targetID: Int64
        package let targetTitle: String
        package let body: String

        package init(id: Int64, targetID: Int64, targetTitle: String, body: String) {
            self.id = id
            self.targetID = targetID
            self.targetTitle = targetTitle
            self.body = body
        }
    }

    /// An `owner_asks` row still `open` at the poll.
    package struct OpenAsk: Codable, Equatable, Sendable {
        package let title: String
        /// The terminal session that filed it; nil for one filed outside the app.
        package let sessionID: Int64?
        /// `owner_asks.kind`. Nil in a snapshot persisted before the kind
        /// was read (the ask is still known by its id, so it is not announced
        /// again) and for a kind this build does not know.
        package let kind: OwnerAskKind?

        package init(title: String, sessionID: Int64? = nil, kind: OwnerAskKind? = nil) {
            self.title = title
            self.sessionID = sessionID
            self.kind = kind
        }

        /// Hand-written only for `kind`: the synthesized decoder would throw
        /// on a kind string this build does not know and lose the whole
        /// snapshot; this one reads it as nil.
        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            title = try c.decode(String.self, forKey: .title)
            sessionID = try c.decodeIfPresent(Int64.self, forKey: .sessionID)
            kind = try c.decodeIfPresent(String.self, forKey: .kind).flatMap(OwnerAskKind.init(rawValue:))
        }

        var isReview: Bool { kind == .review }
        var isReadyWork: Bool { kind == .check || kind == .review }

        /// The notice title: a check or a review is work ready for the
        /// owner, anything else (a question, an unknown kind) a question.
        var noticeTitle: String {
            switch kind {
            case .check: "Ready to check: \(title)"
            case .review: "Ready for review: \(title)"
            case .question, .folder, nil: "Agent asks: \(title)"
            }
        }
    }

    /// A pending `agent_actions` row the project's session proposed.
    package struct PendingAction: Codable, Equatable, Sendable {
        package let id: Int64
        package let tool: String
        package let summary: String

        package init(id: Int64, tool: String, summary: String) {
            self.id = id
            self.tool = tool
            self.summary = summary
        }
    }

    package struct TargetState: Codable, Equatable, Sendable {
        package let title: String
        package let status: String

        package init(title: String, status: String) {
            self.title = title
            self.status = status
        }
    }

    /// A blocked task that needs the owner, as the daemon stamped it
    /// (`targets.needs_owner_at`): one stamp per block.
    package struct OwnerNeed: Codable, Equatable, Sendable {
        package let since: String
        package let question: String
        /// The block is from before blocks were stamped (it has no
        /// `blocked_at`, and no command was stopped on it since): the daemon
        /// stamps all of those after the update, and none is news.
        package let isOld: Bool

        package init(since: String, question: String, isOld: Bool = false) {
            self.since = since
            self.question = question
            self.isOld = isOld
        }
    }

    /// One project's state at a poll. `questions` holds only the agent root
    /// comments past the previous watermark, `pendingActions` only the
    /// pending proposals past `lastActionID`; `ownerTouched` what the owner
    /// changed: the done targets whose newest history row is the owner's
    /// (`WorkbenchOwnerNoticePolicy`, filled by the read) plus this process's
    /// `onOwnerWrite` reports since the previous poll. All three are
    /// transient (`persisted`).
    package struct Snapshot: Codable, Equatable, Sendable {
        package var projectID: Int64
        package var projectName: String
        package var lastAgentCommentID: Int64
        /// The highest `agent_actions` id bound to this project at the poll.
        package var lastActionID: Int64
        package var pendingActions: [PendingAction]
        package var questions: [Question]
        package var targets: [Int64: TargetState]
        /// The open asks by id. An ask is announced when its id first shows.
        package var openAsks: [Int64: OpenAsk]
        /// False for a snapshot persisted before asks existed: which asks it
        /// had seen is unknown, so none is announced from it (the `reviewKnown`
        /// precedent). Not encoded — every snapshot written now knows.
        package var asksKnown: Bool
        /// The tasks that need the owner, by target. One is announced when
        /// its stamp first shows; empty in a snapshot persisted before the
        /// stamps were read, since only old blocks were stamped by then.
        package var needsOwner: [Int64: OwnerNeed]
        package var ownerTouched: Set<WorkbenchSubject>

        package init(
            projectID: Int64,
            projectName: String,
            lastAgentCommentID: Int64,
            questions: [Question],
            targets: [Int64: TargetState],
            ownerTouched: Set<WorkbenchSubject>,
            openAsks: [Int64: OpenAsk] = [:],
            asksKnown: Bool = true,
            lastActionID: Int64 = 0,
            pendingActions: [PendingAction] = [],
            needsOwner: [Int64: OwnerNeed] = [:]
        ) {
            self.projectID = projectID
            self.projectName = projectName
            self.lastAgentCommentID = lastAgentCommentID
            self.lastActionID = lastActionID
            self.pendingActions = pendingActions
            self.questions = questions
            self.targets = targets
            self.openAsks = openAsks
            self.asksKnown = asksKnown
            self.needsOwner = needsOwner
            self.ownerTouched = ownerTouched
        }

        /// The baseline of a project just created in-app: everything after it counts.
        package static func empty(projectID: Int64, projectName: String) -> Self {
            Self(projectID: projectID, projectName: projectName, lastAgentCommentID: 0,
                 questions: [], targets: [:], ownerTouched: [])
        }

        /// What is saved between polls (UserDefaults, outside the database):
        /// no transient field and no company text (#604 S16) — the names
        /// and titles become `ContentDigest`s. `decide` reads only ids,
        /// statuses and watermarks from the previous snapshot; every notice
        /// takes its text from the current one.
        package var persisted: Self {
            var copy = self
            copy.projectName = ContentDigest.of(projectName)
            copy.questions = []
            copy.pendingActions = []
            copy.ownerTouched = []
            copy.targets = targets.mapValues { TargetState(title: ContentDigest.of($0.title), status: $0.status) }
            copy.openAsks = openAsks.mapValues {
                OpenAsk(title: ContentDigest.of($0.title), sessionID: $0.sessionID, kind: $0.kind)
            }
            copy.needsOwner = needsOwner.mapValues {
                OwnerNeed(since: $0.since, question: ContentDigest.of($0.question), isOld: $0.isOld)
            }
            return copy
        }

        private enum CodingKeys: String, CodingKey {
            case projectID, projectName, lastAgentCommentID, lastActionID, pendingActions
            case questions, targets, openAsks, needsOwner, ownerTouched
        }

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            projectID = try c.decode(Int64.self, forKey: .projectID)
            projectName = try c.decode(String.self, forKey: .projectName)
            lastAgentCommentID = try c.decode(Int64.self, forKey: .lastAgentCommentID)
            // A snapshot persisted before proposals were watched has no
            // watermark: the first poll baselines instead of announcing every
            // pending proposal at once.
            lastActionID = try c.decodeIfPresent(Int64.self, forKey: .lastActionID) ?? Self.unknownActionWatermark
            pendingActions = try c.decodeIfPresent([PendingAction].self, forKey: .pendingActions) ?? []
            questions = try c.decode([Question].self, forKey: .questions)
            // A snapshot persisted before asks still carries its retired
            // `documents` key; it is ignored.
            targets = try c.decode([Int64: TargetState].self, forKey: .targets)
            let asks = try c.decodeIfPresent([Int64: OpenAsk].self, forKey: .openAsks)
            openAsks = asks ?? [:]
            asksKnown = asks != nil
            needsOwner = try c.decodeIfPresent([Int64: OwnerNeed].self, forKey: .needsOwner) ?? [:]
            ownerTouched = try c.decode(Set<WorkbenchSubject>.self, forKey: .ownerTouched)
        }

        /// The watermark of a snapshot persisted before proposals were
        /// watched: no edge is read from it.
        package static let unknownActionWatermark: Int64 = -1
    }

    package static func decide(previous: Snapshot, current: Snapshot) -> [WorkbenchNotice] {
        let opened = openedAsks(previous, current)
        return [
            coalesce(questions(previous, current), kind: .agentAsks, in: current),
            coalesce(opened.map(\.notice), kind: .askOpened, in: current, summary: askSummaryTitle(opened.map(\.ask))),
            coalesce(doneTargets(previous, current), kind: .targetDone, in: current),
            coalesce(ownerNeeds(previous, current), kind: .taskNeedsYou, in: current),
            coalesce(proposedActions(previous, current), kind: .actionAwaitsApproval, in: current)
        ].flatMap { $0 }
    }

    // MARK: - Events

    private static func questions(_ previous: Snapshot, _ current: Snapshot) -> [WorkbenchNotice] {
        current.questions.filter { $0.id > previous.lastAgentCommentID }.map { question in
            notice(.agentAsks, current,
                   title: "Agent asks on \(question.targetTitle)",
                   body: "\(current.projectName): \(question.body.prefix(200))",
                   route: WorkbenchRoute(projectID: current.projectID, pane: .board, subjectID: question.targetID),
                   key: "\(question.id)")
        }
    }

    /// An ask open now that the previous poll did not see. The owner's
    /// answer only closes asks, so it is never announced.
    private static func openedAsks(_ previous: Snapshot, _ current: Snapshot) -> [(ask: OpenAsk, notice: WorkbenchNotice)] {
        guard previous.asksKnown else { return [] }
        return current.openAsks.sorted { $0.key < $1.key }.compactMap { id, ask in
            guard previous.openAsks[id] == nil else { return nil }
            // The session it was filed from; one filed outside the app has
            // none, so it lands on the board (the asks stack sits beside it).
            let route = WorkbenchRoute.forAsk(projectID: current.projectID, sessionID: ask.sessionID, askID: id)
            return (ask, notice(.askOpened, current, title: ask.noticeTitle, body: current.projectName,
                                route: route, key: "\(id)"))
        }
    }

    /// A batch of only checks and reviews is ready work; one question in it
    /// keeps the generic title.
    private static func askSummaryTitle(_ asks: [OpenAsk]) -> String {
        if asks.allSatisfy(\.isReview) { return "Ready for review (\(asks.count))" }
        if asks.allSatisfy(\.isReadyWork) { return "Ready to check (\(asks.count))" }
        return summaryTitle(.askOpened, count: asks.count)
    }

    private static func doneTargets(_ previous: Snapshot, _ current: Snapshot) -> [WorkbenchNotice] {
        current.targets.sorted { $0.key < $1.key }.compactMap { id, target in
            guard target.status == "done", let before = previous.targets[id], before.status != "done",
                  !current.ownerTouched.contains(.target(id)) else { return nil }
            return notice(.targetDone, current,
                          title: "\(target.title) done", body: current.projectName,
                          route: WorkbenchRoute(projectID: current.projectID, pane: .board, subjectID: id),
                          key: "\(id)")
        }
    }

    /// The most of a task's name in a notice's title.
    private static let nameLimit = 60

    /// A block whose stamp the previous poll did not see. Go stamps no block
    /// that is an ask: that has its own notice. The title and the body read
    /// on as one sentence, "<task> needs you: <question>"; both are an
    /// agent's text, so what hides in them is shown. A long name is cut, so
    /// the banner has room for the words after it.
    private static func ownerNeeds(_ previous: Snapshot, _ current: Snapshot) -> [WorkbenchNotice] {
        current.needsOwner.sorted { $0.key < $1.key }.compactMap { id, need in
            guard !need.isOld, previous.needsOwner[id]?.since != need.since, let target = current.targets[id] else { return nil }
            let name = HiddenCharacters.visible(target.title)
            return notice(.taskNeedsYou, current,
                          title: "\(name.count > nameLimit ? name.prefix(nameLimit) + "…" : name) needs you:",
                          body: String(HiddenCharacters.visible(need.question).prefix(200)),
                          route: WorkbenchRoute(projectID: current.projectID, pane: .task, subjectID: id),
                          key: "\(id)-\(need.since)")
        }
    }

    /// A proposal the workbench session filed since the previous poll that
    /// still waits for the owner. The card lives in the Inbox → Actions strip.
    private static func proposedActions(_ previous: Snapshot, _ current: Snapshot) -> [WorkbenchNotice] {
        guard previous.lastActionID != Snapshot.unknownActionWatermark else { return [] }
        return current.pendingActions.filter { $0.id > previous.lastActionID }.map { action in
            notice(.actionAwaitsApproval, current,
                   title: "\(ReactionToolCatalog.title(for: action.tool)) awaits your approval",
                   body: "\(current.projectName): \(action.summary.prefix(200))",
                   route: WorkbenchRoute(projectID: current.projectID, pane: .board),
                   key: "\(action.id)")
        }
    }

    // MARK: - Shaping

    /// `summary` overrides the kind's summary title (the asks name ready work).
    private static func coalesce(
        _ notices: [WorkbenchNotice],
        kind: WorkbenchNoticeKind,
        in snapshot: Snapshot,
        summary: String? = nil
    ) -> [WorkbenchNotice] {
        guard notices.count >= coalesceThreshold else { return notices }
        return [notice(kind, snapshot,
                       title: summary ?? summaryTitle(kind, count: notices.count), body: snapshot.projectName,
                       route: WorkbenchRoute(projectID: snapshot.projectID, pane: .board),
                       key: "summary-" + notices.map(\.identifier).joined(separator: ",").hashValueString)]
    }

    private static func summaryTitle(_ kind: WorkbenchNoticeKind, count: Int) -> String {
        switch kind {
        case .agentAsks: "\(count) agent questions"
        case .askOpened: "Waiting for you (\(count))"
        case .targetDone: "\(count) targets done"
        case .taskNeedsYou: "\(count) tasks need you"
        case .actionAwaitsApproval: "\(count) proposals await your approval"
        }
    }

    private static func notice(
        _ kind: WorkbenchNoticeKind, _ snapshot: Snapshot, title: String, body: String, route: WorkbenchRoute, key: String
    ) -> WorkbenchNotice {
        WorkbenchNotice(kind: kind, projectID: snapshot.projectID, title: title, body: body, route: route,
                        identifier: "project-\(snapshot.projectID)-\(kind.rawValue)-\(key)")
    }
}

private extension String {
    /// A short, stable (FNV-1a) digest — Swift's `hashValue` is seeded per
    /// process and would give every relaunch a new identifier.
    var hashValueString: String {
        var hash: UInt64 = 14_695_981_039_346_656_037
        for byte in utf8 {
            hash ^= UInt64(byte)
            hash &*= 1_099_511_628_211
        }
        return String(hash, radix: 16)
    }
}
