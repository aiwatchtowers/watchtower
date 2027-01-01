import Foundation

/// The goal-reached card's words (spec 2026-12-09-watchman-mode §4): what the daemon recorded in its note, and who
/// has the session now — read from the arming rows, not from the note, which tells how things stood at the reach.
package struct WatchmanReachedReport: Equatable, Sendable {
    /// The headline after "Watchman · 09:40 · goal reached — ".
    package let headline: String
    /// Finish session is offered only once nothing hands the session to Watchman any more.
    package let offersFinish: Bool
    /// What the daemon recorded about merging (Go's `leftForOwner`); nil when nothing was left to merge.
    package let merge: String?
    /// How long the goal was handed over; nil when the key carries no start.
    package let lasted: TimeInterval?

    package init(note: String, handedAt: Date?, reachedAt: Date, state: WatchmanArmedState) {
        if !state.isArmed {
            headline = "the session is yours again"
        } else if state.targets.isEmpty, !state.ownRow, let through = state.through {
            headline = "still handed over through session \(through.session): take it back there, or give it a new goal"
        } else if state.targets.isEmpty {
            headline = "the session is still handed over to Watchman: take it back, or give it a new goal"
        } else {
            headline = WatchmanArmingCopy.targetsStillArmed(state.targets)
        }
        offersFinish = !state.isArmed
        merge = Self.recordedMerge(note)
        lasted = handedAt.map { reachedAt.timeIntervalSince($0) }
    }

    /// The paragraph before the last one of the note: Go writes the report, ending with what it left to merge, then
    /// a blank line and who has the work. "Left for you: " is dropped (the card has that heading).
    static func recordedMerge(_ note: String) -> String? {
        let paragraphs = note.components(separatedBy: "\n\n")
        guard paragraphs.count >= 2 else { return nil }
        let line = paragraphs[paragraphs.count - 2].trimmingCharacters(in: .whitespacesAndNewlines)
        if line.hasPrefix("Left for you: ") { return String(line.dropFirst("Left for you: ".count)) }
        if line.hasPrefix("I merged nothing:") { return line }
        return nil
    }
}
