import CoreGraphics
import Foundation
import os

/// How often a feed may be laid out anew from its newest end (`BottomUpPlace.layOutAgain`): some times in a row, then
/// once a `spell`, until it was left alone for two. A row that is put before the content's start again after each one
/// would otherwise keep the feed moving, and the reader could not scroll it.
struct BottomUpRelayoutLimit {
    static let burst = 5
    static let spell: TimeInterval = 1

    private var last: TimeInterval?
    private var run = 0

    /// How long the next one has to wait, 0 for not at all.
    func wait(at now: TimeInterval) -> TimeInterval {
        guard let last, run >= Self.burst, now - last < Self.spell else { return 0 }
        return Self.spell - (now - last)
    }

    mutating func made(at now: TimeInterval) {
        if let last, now - last >= 2 * Self.spell { run = 0 }
        run += 1
        last = now
    }
}

/// Notices a feed that keeps moving with nobody scrolling it. One was seen on the Mac (it went back and forth and took
/// no scrolling until another session was opened) and could not be reproduced, so the next one says what moves it.
struct BottomUpSelfMoves {
    enum Move: String, CaseIterable {
        /// Laid out anew from the newest end.
        case relayout
        /// A layout pass that moved the reader's place.
        case pass
        /// A jump, to the newest end or to a message.
        case jump
        /// The offset, moved by anything but `BottomUpPlace`, turned back.
        case turn
    }

    static let spell: TimeInterval = 2
    /// So many of the feed's own moves in a spell. A streamed reply makes some fifteen passes.
    static let own = 40
    /// So many turns in a spell. A reader makes a few.
    static let turns = 12
    /// Between two reports.
    static let quiet: TimeInterval = 10

    private var made: [(move: Move, at: TimeInterval)] = []
    private var reported: TimeInterval?
    private var way: CGFloat = 0

    /// The counts of the last spell, when they are too many and no report was made lately.
    mutating func made(_ move: Move, at now: TimeInterval) -> String? {
        made.removeAll { now - $0.at >= Self.spell }
        made.append((move, now))
        let turned = made.count { $0.move == .turn }
        guard turned >= Self.turns || made.count - turned >= Self.own else { return nil }
        if let reported, now - reported < Self.quiet { return nil }
        reported = now
        return Move.allCases.map { move in "\(move.rawValue)=\(made.count { $0.move == move })" }.joined(separator: " ")
    }

    /// The offset went from `old` to `new`; true when it went the other way before.
    mutating func turns(from old: CGFloat, to new: CGFloat) -> Bool {
        guard abs(new - old) > 0.5 else { return false }
        defer { way = new - old }
        return way * (new - old) < 0
    }
}

/// The report's line: counts and sizes, never a message's text.
enum BottomUpMovesLog {
    private static let logger = Logger(subsystem: "WatchtowerChat", category: "FeedMoves")

    static func write(_ line: String) {
        logger.notice("chat feed keeps moving: \(line, privacy: .public)")
    }
}
