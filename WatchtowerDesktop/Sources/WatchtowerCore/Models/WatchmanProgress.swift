import Foundation

/// `watchtower watchman progress --json` (Go's `watchmangoal.Progress`): how far the session's own target is.
package struct WatchmanProgress: Equatable, Sendable, Decodable {
    package enum Stage: String, Sendable, CaseIterable {
        case plan, code, review, merged
    }

    package struct Round: Equatable, Sendable, Decodable {
        package let start: Date?
        package let end: Date?
        package let sentBack: Bool

        private enum CodingKeys: String, CodingKey { case start, end, sentBack = "sent_back" }

        package init(from decoder: Decoder) throws {
            let box = try decoder.container(keyedBy: CodingKeys.self)
            start = try box.decodeIfPresent(String.self, forKey: .start).flatMap(AutomationDates.parse)
            end = try box.decodeIfPresent(String.self, forKey: .end).flatMap(AutomationDates.parse)
            sentBack = try box.decodeIfPresent(Bool.self, forKey: .sentBack) ?? false
        }
    }

    package struct Item: Identifiable, Equatable, Sendable, Decodable {
        package let targetID: Int64
        package let title: String
        /// nil: a stage this build does not know.
        package let stage: Stage?
        package let blocked: Bool
        /// What holds a blocked task; nil when the tower did not say, or it does not read.
        package let block: WatchmanBlock?
        package let snoozedUntil: Date?
        /// What the agent does at the moment; empty when nobody knows.
        package let now: String
        package let sinceChange: TimeInterval
        /// 0: no session.
        package let sessionID: Int64
        package let rounds: [Round]
        // `serves` and `changes` are decoded to keep Go's golden contract
        // (internal/watchmangoal/testdata/progress.json); the Mac does not show them.
        /// The criteria it serves, by id, in the goal's order: those whose judge cited its PR, branch or commits.
        package let serves: [Int64]
        package let changes: Changes
        /// A line to its agent that waits or did not go in; nil: none.
        package let line: Line?
        /// When the tool call in `now` started; nil: no open call.
        package let nowSince: Date?
        /// Parked by the stall watch: the only thing that says "stalled".
        package let stalled: Bool
        /// Its open call already has a card for the owner.
        package let longCall: Bool
        /// Since when a stalled task's agent stands; nil: not stalled, or an older CLI.
        package let stalledSince: Date?
        /// When a stalled task's session replaced a stalled one; nil: never, or that start failed.
        package let restartedAt: Date?

        package var id: Int64 { targetID }

        private enum CodingKeys: String, CodingKey {
            case targetID = "target_id", title, stage, blocked, block, snoozedUntil = "snoozed_until", now
            case sinceChange = "since_change_ns", sessionID = "session_id", rounds, serves, changes, line
            case nowSince = "now_since", stalled, longCall = "long_call"
            case stalledSince = "stalled_since", restartedAt = "restarted_at"
        }

        package init(from decoder: Decoder) throws {
            let box = try decoder.container(keyedBy: CodingKeys.self)
            targetID = try box.decode(Int64.self, forKey: .targetID)
            title = try box.decode(String.self, forKey: .title)
            stage = Stage(rawValue: try box.decode(String.self, forKey: .stage))
            blocked = try box.decodeIfPresent(Bool.self, forKey: .blocked) ?? false
            block = WatchmanBlock.read(box, .block)
            snoozedUntil = try box.decodeIfPresent(String.self, forKey: .snoozedUntil).flatMap(AutomationDates.parse)
            now = try box.decodeIfPresent(String.self, forKey: .now) ?? ""
            sinceChange = try Double(box.decodeIfPresent(Int64.self, forKey: .sinceChange) ?? 0) / 1_000_000_000
            sessionID = try box.decodeIfPresent(Int64.self, forKey: .sessionID) ?? 0
            rounds = try box.decodeIfPresent([Round].self, forKey: .rounds) ?? []
            serves = try box.decodeIfPresent([Int64].self, forKey: .serves) ?? []
            changes = try box.decodeIfPresent(Changes.self, forKey: .changes) ?? Changes()
            line = try box.decodeIfPresent(Line.self, forKey: .line)
            nowSince = try box.decodeIfPresent(String.self, forKey: .nowSince).flatMap(AutomationDates.parse)
            stalled = try box.decodeIfPresent(Bool.self, forKey: .stalled) ?? false
            longCall = try box.decodeIfPresent(Bool.self, forKey: .longCall) ?? false
            stalledSince = try box.decodeIfPresent(String.self, forKey: .stalledSince).flatMap(AutomationDates.parse)
            restartedAt = try box.decodeIfPresent(String.self, forKey: .restartedAt).flatMap(AutomationDates.parse)
        }

        /// The goal's own target as a row: it is held, and has no tasks.
        package init(goal targetID: Int64, title: String, block: WatchmanBlock) {
            self.targetID = targetID
            self.title = title
            self.block = block
            stage = nil
            blocked = true
            snoozedUntil = nil
            now = ""
            sinceChange = 0
            sessionID = 0
            rounds = []
            serves = []
            changes = Changes()
            line = nil
            nowSince = nil
            stalled = false
            longCall = false
            stalledSince = nil
            restartedAt = nil
        }
    }

    /// A line Watchman sent to an agent that did not arrive (Go's `watchmangoal.LineState`).
    package struct Line: Equatable, Sendable, Decodable {
        package let messageID: Int64
        package let sessionID: Int64
        /// queued, delivering or failed.
        package let state: String
        /// Why it failed, or what holds it now ("agent_busy"); "" = not known.
        package let reason: String
        package let queuedAt: Date?

        private enum CodingKeys: String, CodingKey {
            case messageID = "message_id", sessionID = "session_id", state, reason, queuedAt = "queued_at"
        }

        package init(from decoder: Decoder) throws {
            let box = try decoder.container(keyedBy: CodingKeys.self)
            messageID = try box.decode(Int64.self, forKey: .messageID)
            sessionID = try box.decode(Int64.self, forKey: .sessionID)
            state = try box.decode(String.self, forKey: .state)
            reason = try box.decodeIfPresent(String.self, forKey: .reason) ?? ""
            queuedAt = try box.decodeIfPresent(String.self, forKey: .queuedAt).flatMap(AutomationDates.parse)
        }
    }

    /// A task's changes as the tower has them stored (Go's `watchmangoal.TaskChanges`): its PR as the PR cache last
    /// saw it, and the heads its review rounds looked at.
    package struct Changes: Equatable, Sendable, Decodable {
        /// 0 = no PR known.
        package let pr: Int64
        /// merged, open, closed, none, unknown; "" = never checked.
        package let prState: String
        package let branch: String
        package let additions: Int64?
        package let deletions: Int64?
        /// Short hashes, newest first.
        package let commits: [String]

        package var isEmpty: Bool { pr == 0 && branch.isEmpty && additions == nil && deletions == nil && commits.isEmpty }

        package init(
            pr: Int64 = 0,
            prState: String = "",
            branch: String = "",
            additions: Int64? = nil,
            deletions: Int64? = nil,
            commits: [String] = []
        ) {
            self.pr = pr
            self.prState = prState
            self.branch = branch
            self.additions = additions
            self.deletions = deletions
            self.commits = commits
        }

        private enum CodingKeys: String, CodingKey { case pr, prState = "pr_state", branch, additions, deletions, commits }

        package init(from decoder: Decoder) throws {
            let box = try decoder.container(keyedBy: CodingKeys.self)
            pr = try box.decodeIfPresent(Int64.self, forKey: .pr) ?? 0
            prState = try box.decodeIfPresent(String.self, forKey: .prState) ?? ""
            branch = try box.decodeIfPresent(String.self, forKey: .branch) ?? ""
            additions = try box.decodeIfPresent(Int64.self, forKey: .additions)
            deletions = try box.decodeIfPresent(Int64.self, forKey: .deletions)
            commits = try box.decodeIfPresent([String].self, forKey: .commits) ?? []
        }
    }

    package struct Event: Equatable, Sendable, Decodable {
        package enum Ref: Equatable, Sendable {
            case target(Int64), criterion(Int64), item(Int64)
        }

        package let at: Date?
        package let kind: String
        package let text: String
        package let ref: Ref?

        private enum CodingKeys: String, CodingKey { case at, kind, text, ref }

        package init(from decoder: Decoder) throws {
            let box = try decoder.container(keyedBy: CodingKeys.self)
            at = try box.decodeIfPresent(String.self, forKey: .at).flatMap(AutomationDates.parse)
            kind = try box.decodeIfPresent(String.self, forKey: .kind) ?? ""
            text = try box.decode(String.self, forKey: .text)
            let parts = try (box.decodeIfPresent(String.self, forKey: .ref) ?? "").split(separator: ":")
            switch (parts.first, parts.last.flatMap { Int64($0) }) {
            case ("target", let id?): ref = .target(id)
            case ("criterion", let id?): ref = .criterion(id)
            case ("item", let id?): ref = .item(id)
            default: ref = nil
            }
        }
    }

    /// One criterion's tasks (Go's `watchmangoal.CriterionProgress`).
    package struct Criterion: Identifiable, Equatable, Sendable, Decodable {
        package let id: Int64
        /// 0: Watchman named none.
        package let tasks: Int
        package let merged: Int
        /// Its tasks that are not merged, in the board's order.
        package let waitsFor: [Int64]
        /// Nothing could settle its text: it needs a new one.
        package let uncheckable: Bool
        /// All its tasks are merged and the judge read it after the last merge. False with all merged: checked now.
        package let judgedAfterMerge: Bool

        private enum CodingKeys: String, CodingKey {
            case id, tasks, merged, waitsFor = "waits_for", uncheckable, judgedAfterMerge = "judged_after_merge"
        }

        package init(
            id: Int64,
            tasks: Int = 0,
            merged: Int = 0,
            waitsFor: [Int64] = [],
            uncheckable: Bool = false,
            judgedAfterMerge: Bool = false
        ) {
            self.id = id
            self.tasks = tasks
            self.merged = merged
            self.waitsFor = waitsFor
            self.uncheckable = uncheckable
            self.judgedAfterMerge = judgedAfterMerge
        }

        package init(from decoder: Decoder) throws {
            let box = try decoder.container(keyedBy: CodingKeys.self)
            id = try box.decode(Int64.self, forKey: .id)
            tasks = try box.decodeIfPresent(Int.self, forKey: .tasks) ?? 0
            merged = try box.decodeIfPresent(Int.self, forKey: .merged) ?? 0
            waitsFor = try box.decodeIfPresent([Int64].self, forKey: .waitsFor) ?? []
            uncheckable = try box.decodeIfPresent(Bool.self, forKey: .uncheckable) ?? false
            judgedAfterMerge = try box.decodeIfPresent(Bool.self, forKey: .judgedAfterMerge) ?? false
        }
    }

    package let targetID: Int64
    package let met: Int
    package let total: Int
    package let merged: Int
    package let tasks: Int
    package let running: Int
    package let roundsToday: Int
    package let decisions: Int
    package let corrections: Int
    package let items: [Item]
    /// Today's, newest first.
    package let timeline: [Event]
    /// The live session on the goal's target itself, 0 without one: no task,
    /// in no total, but its agent's `rootNow` is a live line.
    package let rootSessionID: Int64
    package let rootNow: String
    /// What holds the goal's target itself, when it is blocked and has no tasks.
    package let block: WatchmanBlock?
    /// One per criterion, in the goal's order.
    package let criteria: [Criterion]
    /// Every task is merged, and only a criterion that needs a new text holds the goal.
    package let heldByRewrite: Bool
    /// The groups of tasks its sessions work on under another target, the most open first; in no count above.
    package let elsewhere: [Elsewhere]
    /// A line to the agent on the goal's target itself that waits or did not go in; nil: none.
    package let rootLine: Line?

    /// Go's `watchmangoal.ElsewhereTarget`.
    package struct Elsewhere: Identifiable, Equatable, Sendable, Decodable {
        package let targetID: Int64
        package let title: String
        package let openLeaves: Int
        /// Watchman may move it under the goal without a card.
        package let clean: Bool

        package var id: Int64 { targetID }

        private enum CodingKeys: String, CodingKey { case targetID = "target_id", title, openLeaves = "open_leaves", clean }
    }

    private enum CodingKeys: String, CodingKey {
        case targetID = "target_id", met, total, merged, tasks, running, roundsToday = "rounds_today"
        case decisions, corrections, block, items, timeline, rootSessionID = "root_session_id", rootNow = "root_now"
        case criteria, heldByRewrite = "held_by_rewrite", elsewhere, rootLine = "root_line"
    }

    package init(from decoder: Decoder) throws {
        let box = try decoder.container(keyedBy: CodingKeys.self)
        targetID = try box.decode(Int64.self, forKey: .targetID)
        met = try box.decode(Int.self, forKey: .met)
        total = try box.decode(Int.self, forKey: .total)
        merged = try box.decode(Int.self, forKey: .merged)
        tasks = try box.decode(Int.self, forKey: .tasks)
        running = try box.decode(Int.self, forKey: .running)
        roundsToday = try box.decode(Int.self, forKey: .roundsToday)
        decisions = try box.decode(Int.self, forKey: .decisions)
        corrections = try box.decode(Int.self, forKey: .corrections)
        // Go's nil slice is `null`.
        items = try box.decodeIfPresent([Item].self, forKey: .items) ?? []
        timeline = try box.decodeIfPresent([Event].self, forKey: .timeline) ?? []
        // Absent from an older CLI's reply.
        rootSessionID = try box.decodeIfPresent(Int64.self, forKey: .rootSessionID) ?? 0
        rootNow = try box.decodeIfPresent(String.self, forKey: .rootNow) ?? ""
        elsewhere = try box.decodeIfPresent([Elsewhere].self, forKey: .elsewhere) ?? []
        block = WatchmanBlock.read(box, .block)
        criteria = try box.decodeIfPresent([Criterion].self, forKey: .criteria) ?? []
        heldByRewrite = try box.decodeIfPresent(Bool.self, forKey: .heldByRewrite) ?? false
        rootLine = try box.decodeIfPresent(Line.self, forKey: .rootLine)
    }
}

/// The command's whole reply.
package struct WatchmanProgressReply: Decodable, Sendable {
    package let ok: Bool
    package let progress: WatchmanProgress?
    package let error: String?
}
