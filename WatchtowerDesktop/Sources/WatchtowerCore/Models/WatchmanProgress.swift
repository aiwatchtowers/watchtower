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
        package let snoozedUntil: Date?
        /// What the agent does at the moment; empty when nobody knows.
        package let now: String
        package let sinceChange: TimeInterval
        /// 0: no session.
        package let sessionID: Int64
        package let rounds: [Round]

        package var id: Int64 { targetID }

        private enum CodingKeys: String, CodingKey {
            case targetID = "target_id", title, stage, blocked, snoozedUntil = "snoozed_until", now
            case sinceChange = "since_change_ns", sessionID = "session_id", rounds
        }

        package init(from decoder: Decoder) throws {
            let box = try decoder.container(keyedBy: CodingKeys.self)
            targetID = try box.decode(Int64.self, forKey: .targetID)
            title = try box.decode(String.self, forKey: .title)
            stage = Stage(rawValue: try box.decode(String.self, forKey: .stage))
            blocked = try box.decodeIfPresent(Bool.self, forKey: .blocked) ?? false
            snoozedUntil = try box.decodeIfPresent(String.self, forKey: .snoozedUntil).flatMap(AutomationDates.parse)
            now = try box.decodeIfPresent(String.self, forKey: .now) ?? ""
            sinceChange = try Double(box.decodeIfPresent(Int64.self, forKey: .sinceChange) ?? 0) / 1_000_000_000
            sessionID = try box.decodeIfPresent(Int64.self, forKey: .sessionID) ?? 0
            rounds = try box.decodeIfPresent([Round].self, forKey: .rounds) ?? []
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

    private enum CodingKeys: String, CodingKey {
        case targetID = "target_id", met, total, merged, tasks, running, roundsToday = "rounds_today"
        case decisions, corrections, items, timeline, rootSessionID = "root_session_id", rootNow = "root_now"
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
    }
}

/// The command's whole reply.
package struct WatchmanProgressReply: Decodable, Sendable {
    package let ok: Bool
    package let progress: WatchmanProgress?
    package let error: String?
}
