import XCTest
@testable import WatchtowerDesktop

/// The turns the opens of a center's rows took (`TerminalCenter.takeOpen`),
/// so that a test of two overlapping opens waits for the second one's turn
/// before it lets the first go on.
@MainActor
final class OpenTurns {
    private(set) var taken: [TerminalCenter.OpenTurn] = []
    private var waiting: (count: Int, reached: XCTestExpectation)?

    init(_ center: TerminalCenter) {
        center.onTakeOpen = { [weak self] _, turn in
            guard let self else { return }
            taken.append(turn)
            if let waiting, taken.count >= waiting.count { waiting.reached.fulfill() }
        }
    }

    /// Waits, bounded, until `count` opens have taken their turn.
    func reached(_ count: Int, file: StaticString = #filePath, line: UInt = #line) async {
        guard taken.count < count else { return }
        let reached = XCTestExpectation(description: "\(count) opens took a turn")
        reached.assertForOverFulfill = false
        waiting = (count, reached)
        let result = await XCTWaiter().fulfillment(of: [reached], timeout: 10)
        waiting = nil
        XCTAssertEqual(result, .completed, "\(taken.count) of \(count) opens took a turn", file: file, line: line)
    }
}

/// Holds its first caller until `open()`; any later one passes.
@MainActor
final class PauseOnce {
    private var used = false
    private let arrived = XCTestExpectation(description: "the first caller is held")
    private let (gate, release) = AsyncStream<Void>.makeStream()

    func pass() async {
        guard !used else { return }
        used = true
        arrived.fulfill()
        for await _ in gate {}
    }

    /// Waits, bounded, until the first caller is held.
    func reached(file: StaticString = #filePath, line: UInt = #line) async {
        let result = await XCTWaiter().fulfillment(of: [arrived], timeout: 10)
        XCTAssertEqual(result, .completed, "nobody came to the pause", file: file, line: line)
    }

    func open() { release.finish() }
}
