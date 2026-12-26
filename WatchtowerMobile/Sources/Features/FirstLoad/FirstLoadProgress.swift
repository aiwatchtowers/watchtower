import Foundation
import WatchtowerSync

/// One line of the first load's list (#3549).
enum FirstLoadSection: CaseIterable {
    case workbenches, inbox, calendar

    var title: String {
        switch self {
        case .workbenches: "Workbenches and sessions"
        case .inbox: "Inbox"
        case .calendar: "Calendar and recordings"
        }
    }

    var kinds: Set<SliceKind> {
        switch self {
        case .workbenches:
            [
                .workbench, .workbenchTarget, .workbenchComment, .terminalSession, .ownerAsk, .sessionReport,
                .sessionTimeline, .sessionChat, .permissionRequest, .askAlert, .watchmanSession, .orchestratorFeed,
                .orchestratorSetup
            ]
        case .inbox: [.inboxFolder, .inboxCard, .inboxBriefDay]
        case .calendar: [.calendarEvent, .meetingTranscript, .recordingJob]
        }
    }

    /// The numbers of this section's kinds, by raw kind.
    func only(_ numbers: [String: Int]) -> [String: Int] {
        numbers.filter { entry in kinds.contains { $0.rawValue == entry.key } }
    }
}

enum FirstLoadRowState: Equatable {
    case loading, done
    /// The load ended and brought nothing here.
    case empty
    /// The load ended without a kind of this section (`FirstLoadHint.missing`).
    case missing
}

struct FirstLoadRow: Equatable {
    let section: FirstLoadSection
    let state: FirstLoadRowState
}

enum FirstLoadPhase: Equatable {
    case loading
    /// 30 s in the foreground with nothing new.
    case slow
    /// The last fetch failed and none runs.
    case stopped(offline: Bool)
    /// The load ended, but the Mac could not send some kinds; the mark stays until it does.
    case gap
}

/// The first load of a linked tower as the screen and the strip show it. nil on the session = no first load pending.
struct FirstLoadProgress: Equatable {
    var phase: FirstLoadPhase
    var received: Int
    /// nil = no count from the Mac: a moving bar, no numbers.
    var total: Int?
    /// 0...99, never back; nil with `total` nil.
    var percent: Int?
    var rows: [FirstLoadRow]
    /// The owner tapped Open now: the screen does not return after a restart.
    var openedEarly: Bool
}

/// What the end of the first load depends on. `fetchedSinceMark` and `fetchedSinceReady`: a successful fetch began
/// after that moment, and the last fetch did not fail.
struct FirstLoadEndInput {
    var onRelay, fetchedSinceMark, loadComplete, heartbeatHere, capabilityOn, fetchedSinceReady: Bool
    var hint: FirstLoadHint?
}

/// The first load's rules, pure (#3549).
enum FirstLoadRules {
    /// Rows here of those the hub expects. A kind counts up to its expected number, so rows of an earlier link never
    /// go over the total. With no count: every row, and no total.
    static func received(counts: [String: Int], hint: FirstLoadHint?) -> (received: Int, total: Int?) {
        let kinds = hint?.kinds ?? [:]
        let total = kinds.values.reduce(0, +)
        guard total > 0 else { return (counts.values.reduce(0, +), nil) }
        return (kinds.reduce(0) { $0 + min(counts[$1.key] ?? 0, $1.value) }, total)
    }

    /// Never under `highest` (the total may grow), at most 99: only the end of the load is 100.
    static func percent(received: Int, total: Int?, highest: Int) -> Int? {
        guard let total, total > 0 else { return nil }
        return min(max(received * 100 / total, highest), 99)
    }

    /// The list. While the load runs, a section with an expected number is done at that number; one without is done
    /// once `settled`. `ended` settles every row. `inboxOff`: the company's policy keeps the Inbox off the phone.
    static func rows(
        counts: [String: Int], hint: FirstLoadHint?, settled: Set<FirstLoadSection>, ended: Bool, inboxOff: Bool
    ) -> [FirstLoadRow] {
        FirstLoadSection.allCases.filter { $0 != .inbox || !inboxOff }.map { section in
            let here = section.only(counts)
            if ended {
                let missing = section.kinds.contains { hint?.missing?.contains($0.rawValue) == true }
                let hasRows = here.values.contains { $0 > 0 }
                return FirstLoadRow(section: section, state: missing ? .missing : hasRows ? .done : .empty)
            }
            let expected = section.only(hint?.kinds ?? [:])
            let isDone = if expected.values.contains(where: { $0 > 0 }) {
                expected.allSatisfy { here[$0.key] ?? 0 >= $0.value }
            } else {
                settled.contains(section)
            }
            return FirstLoadRow(section: section, state: isDone ? .done : .loading)
        }
    }

    /// Whether the load is over. The counts take no part: the hub counts what it holds, not what was sent.
    static func hasEnded(_ input: FirstLoadEndInput) -> Bool {
        guard input.fetchedSinceMark, input.loadComplete, input.heartbeatHere else { return false }
        // Over iCloud, and from a hub older than the hint, nothing more is known.
        guard input.onRelay, input.capabilityOn else { return true }
        return input.hint?.ready == true && input.fetchedSinceReady
    }
}
