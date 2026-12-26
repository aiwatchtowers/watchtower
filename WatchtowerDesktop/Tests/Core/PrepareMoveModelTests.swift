import Foundation
import XCTest
@testable import WatchtowerCore

/// The Prepare to move sheet's states (spec §5.8, §8.1, mockups §5).
final class PrepareMoveModelTests: XCTestCase {
    private typealias State = PrepareMoveModel.State

    private static let answer = RecoveryCreateAnswer(
        ok: true, phrase: "K7QM-3XRT-P2WD-N5FH-ZB4L-6CJE", createdAt: "2026-12-14T10:00:00Z", replaced: false)

    func testIntroWorkingPhraseDone() {
        var state = State.closed
        XCTAssertFalse(state.isPresented)
        state.open(replacing: false)
        XCTAssertEqual(state, .intro(replacing: false))
        XCTAssertTrue(state.isPresented)
        XCTAssertTrue(state.isDismissable)
        XCTAssertEqual(state.createButton, "Create Recovery Phrase")
        XCTAssertNil(state.replacesLine)

        XCTAssertTrue(state.start())
        XCTAssertEqual(state, .working)
        XCTAssertFalse(state.isDismissable, "the sheet cannot be dismissed while the CLI runs")
        XCTAssertFalse(state.start(), "one create at a time")
        state.close()
        XCTAssertEqual(state, .working, "Cancel does not exist while working")

        state.finish(.success(Self.answer))
        XCTAssertEqual(state, .phrase("K7QM-3XRT-P2WD-N5FH-ZB4L-6CJE"))
        XCTAssertFalse(state.isDismissable, "Done is the only way out")
        state.close()
        XCTAssertEqual(state, .phrase("K7QM-3XRT-P2WD-N5FH-ZB4L-6CJE"), "closing keeps the phrase")
        state.open(replacing: true)
        XCTAssertEqual(state, .phrase("K7QM-3XRT-P2WD-N5FH-ZB4L-6CJE"), "reopening shows the phrase again")

        state.acknowledge()
        XCTAssertEqual(state, .closed)
        XCTAssertFalse(state.isPresented)
    }

    /// The phrase is shown in six groups of four whatever the CLI's spacing.
    func testPhraseIsGrouped() {
        var state = State.working
        state.finish(.success(RecoveryCreateAnswer(
            ok: true, phrase: "k7qm3xrtp2wdn5fhzb4l6cje", createdAt: "2026-12-14T10:00:00Z", replaced: true)))
        guard case .phrase(let text) = state else { return XCTFail("\(state)") }
        XCTAssertEqual(text, "K7QM-3XRT-P2WD-N5FH-ZB4L-6CJE")
        XCTAssertEqual(text.split(separator: "-").map(\.count), [4, 4, 4, 4, 4, 4])
    }

    func testReplaceWordingWhenAFileIsPresent() {
        var state = State.closed
        state.open(replacing: true)
        XCTAssertEqual(state.createButton, "Replace Recovery Phrase")
        XCTAssertEqual(state.replacesLine,
                       "This replaces your current recovery phrase; the old one stops working with this Mac's file.")
    }

    func testCLIErrorShownAsIs() {
        let sentence = "Another Watchtower process is changing the database key. Try again in a moment."
        var state = State.closed
        state.open(replacing: false)
        _ = state.start()
        state.finish(.failure(.answer(RecoveryErrorAnswer(error: .busy, message: sentence))))
        XCTAssertEqual(state, .error(sentence))
        XCTAssertTrue(state.isDismissable)
        state.close()
        XCTAssertEqual(state, .closed, "Close")

        state = .working
        state.finish(.failure(.launch("Watchtower couldn't finish (exit code 2).")))
        XCTAssertEqual(state, .error("Watchtower couldn't finish (exit code 2)."))
    }

    func testPhraseIsGoneAfterDone() {
        var state = State.working
        state.finish(.success(Self.answer))
        state.acknowledge()
        XCTAssertEqual(state, .closed)
        XCTAssertFalse("\(state)".contains("K7QM"))
        state.open(replacing: true)
        XCTAssertEqual(state, .intro(replacing: true), "the next open starts over")
    }

    /// Moves that do not belong to a state change nothing.
    func testStrayMovesAreIgnored() {
        var state = State.closed
        XCTAssertFalse(state.start())
        state.finish(.success(Self.answer))
        XCTAssertEqual(state, .closed, "an answer with no create running")
        state.acknowledge()
        XCTAssertEqual(state, .closed)

        state.open(replacing: false)
        state.acknowledge()
        XCTAssertEqual(state, .intro(replacing: false), "Done exists only on the phrase")
        state.close()
        XCTAssertEqual(state, .closed, "Cancel")
    }
}
