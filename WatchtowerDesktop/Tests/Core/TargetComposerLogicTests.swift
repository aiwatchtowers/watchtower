import XCTest
@testable import WatchtowerCore

final class TargetComposerLogicTests: XCTestCase {
    func testSingleLineTextIsItsOwnTitle() {
        XCTAssertEqual(
            TargetComposerLogic.deriveTitle(from: "Ship the release"),
            "Ship the release"
        )
    }

    func testFirstLineOfMultilineText() {
        let text = "Ship the release\nWalk the transcripts\nGather Jira data"
        XCTAssertEqual(TargetComposerLogic.deriveTitle(from: text), "Ship the release")
    }

    func testLeadingBlankLinesAreSkipped() {
        let text = "\n\n   \nShip the release\nmore context"
        XCTAssertEqual(TargetComposerLogic.deriveTitle(from: text), "Ship the release")
    }

    func testFirstLineIsTrimmed() {
        XCTAssertEqual(
            TargetComposerLogic.deriveTitle(from: "   Ship the release  \nrest"),
            "Ship the release"
        )
    }

    func testEmptyAndWhitespaceOnlyTextYieldEmptyTitle() {
        XCTAssertEqual(TargetComposerLogic.deriveTitle(from: ""), "")
        XCTAssertEqual(TargetComposerLogic.deriveTitle(from: "  \n\t\n  "), "")
    }

    func testLineAtExactCapIsNotTruncated() {
        let line = String(repeating: "abcde ", count: 20)
            .trimmingCharacters(in: .whitespaces)  // 119 chars
        XCTAssertLessThanOrEqual(line.count, TargetComposerLogic.titleCap)
        XCTAssertEqual(TargetComposerLogic.deriveTitle(from: line), line)
    }

    func testLongLineIsCappedOnAWordBoundary() {
        let line = String(repeating: "word ", count: 40)
            .trimmingCharacters(in: .whitespaces)  // 199 chars
        let title = TargetComposerLogic.deriveTitle(from: line)
        XCTAssertTrue(title.hasSuffix("…"))
        XCTAssertLessThanOrEqual(title.count, TargetComposerLogic.titleCap + 1)
        // The cut lands on a word boundary: dropping the ellipsis leaves a
        // prefix of the line whose next character in the line is a space.
        let base = String(title.dropLast())
        XCTAssertFalse(base.hasSuffix(" "))
        XCTAssertTrue(line.hasPrefix(base + " "))
    }

    func testUnbrokenTokenFallsBackToHardCut() {
        let line = String(repeating: "x", count: 200)
        let title = TargetComposerLogic.deriveTitle(from: line)
        XCTAssertEqual(title, String(repeating: "x", count: TargetComposerLogic.titleCap) + "…")
    }

    // MARK: - split (quiet start, part 3: Create keeps every character)

    func testSplitKeepsEveryCharacter() {
        // One line: the title, and nothing for the Intent.
        var parts = TargetComposerLogic.split("Prepare the client demo")
        XCTAssertEqual(parts.title, "Prepare the client demo")
        XCTAssertEqual(parts.intent, "")

        // Many lines: the rest is the Intent. Blank lines at its start and end
        // go, the ones inside stay.
        parts = TargetComposerLogic.split("Prepare the client demo\n\n\nShow the new report.\n\nThe call is on Friday.\n\n")
        XCTAssertEqual(parts.title, "Prepare the client demo")
        XCTAssertEqual(parts.intent, "Show the new report.\n\nThe call is on Friday.")

        // Empty first lines are skipped; an indented line keeps its indent.
        parts = TargetComposerLogic.split("\n   \n  Prepare the demo  \n  - the report\n  - the numbers")
        XCTAssertEqual(parts.title, "Prepare the demo")
        XCTAssertEqual(parts.intent, "  - the report\n  - the numbers")

        // A 300-character line: the title is cut at a word, and the whole
        // line opens the Intent.
        let long = String(repeating: "word ", count: 60).trimmingCharacters(in: .whitespaces)
        XCTAssertEqual(long.count, 299)
        parts = TargetComposerLogic.split(long + "\n\nThe rest.")
        XCTAssertEqual(parts.title, TargetComposerLogic.deriveTitle(from: long))
        XCTAssertTrue(parts.title.hasSuffix("…"))
        XCTAssertTrue(long.hasPrefix(String(parts.title.dropLast()) + " "))
        XCTAssertEqual(parts.intent, long + "\n\nThe rest.")
        parts = TargetComposerLogic.split(long)
        XCTAssertEqual(parts.intent, long, "a cut title alone still keeps the whole line")

        // An unbroken 200-character word: 120 and "…".
        let word = String(repeating: "x", count: 200)
        parts = TargetComposerLogic.split(word)
        XCTAssertEqual(parts.title, String(repeating: "x", count: 120) + "…")
        XCTAssertEqual(parts.intent, word)

        // Exactly 120: not cut, so nothing is repeated in the Intent.
        let exact = String(repeating: "y", count: 120)
        parts = TargetComposerLogic.split(exact)
        XCTAssertEqual(parts.title, exact)
        XCTAssertEqual(parts.intent, "")

        // 121 emoji of several code points each count as 121 characters.
        let family = "👨‍👩‍👧‍👦"
        XCTAssertGreaterThan(family.unicodeScalars.count, 1)
        let emoji = String(repeating: family, count: 121)
        parts = TargetComposerLogic.split(emoji)
        XCTAssertEqual(parts.title, String(repeating: family, count: 120) + "…")
        XCTAssertEqual(parts.intent, emoji)

        // Nothing to split.
        parts = TargetComposerLogic.split("  \n\t\n ")
        XCTAssertEqual(parts.title, "")
        XCTAssertEqual(parts.intent, "")
    }

    // MARK: - brainstormText (what the target's page sends)

    func testPageBrainstormTextIsTheTitleThenTheIntent() {
        XCTAssertEqual(TargetComposerLogic.brainstormText(title: "Prepare the demo", intent: "Show the report."),
                       "Prepare the demo\n\nShow the report.")
        XCTAssertEqual(TargetComposerLogic.brainstormText(title: "Prepare the demo", intent: "  \n"),
                       "Prepare the demo")
    }

    /// A title `split` cut is not sent when the Intent already opens with the
    /// whole line; an ordinary title ending in "…" is.
    func testPageBrainstormTextNeverRepeatsACutTitle() {
        let long = String(repeating: "word ", count: 60).trimmingCharacters(in: .whitespaces)
        let parts = TargetComposerLogic.split(long + "\nThe rest.")
        XCTAssertEqual(TargetComposerLogic.brainstormText(title: parts.title, intent: parts.intent), parts.intent)
        XCTAssertEqual(TargetComposerLogic.brainstormText(title: "Wait…", intent: "For the numbers."),
                       "Wait…\n\nFor the numbers.")
        XCTAssertEqual(TargetComposerLogic.brainstormText(title: "Wait…", intent: "Waiting is fine."),
                       "Wait…\n\nWaiting is fine.", "only a cut at the title's length counts")
    }

    /// D14: the sheet sends the text as written, the page sends the title, a
    /// blank line and the Intent. Both are the same brainstorm when only the
    /// blank lines between the two differ; a changed word is another one.
    func testSameBrainstormIgnoresOnlyTheBlankLinesAfterTheTitle() {
        let written = "Prepare the client demo\nShow the new report.\n\nThe call is on Friday."
        let parts = TargetComposerLogic.split(written)
        let fromPage = TargetComposerLogic.brainstormText(title: parts.title, intent: parts.intent)
        XCTAssertNotEqual(written, fromPage)
        XCTAssertTrue(TargetComposerLogic.isSameBrainstorm(written, fromPage))
        XCTAssertTrue(TargetComposerLogic.isSameBrainstorm("  " + written + "\n", written))
        XCTAssertTrue(TargetComposerLogic.isSameBrainstorm("Call the bank", "Call the bank"))

        // A cut title: the page sends the Intent alone, which is the text.
        let long = String(repeating: "word ", count: 60).trimmingCharacters(in: .whitespaces) + "\nThe rest."
        let cut = TargetComposerLogic.split(long)
        XCTAssertTrue(TargetComposerLogic.isSameBrainstorm(
            long, TargetComposerLogic.brainstormText(title: cut.title, intent: cut.intent)))

        XCTAssertFalse(TargetComposerLogic.isSameBrainstorm(written, written + " At noon."))
        XCTAssertFalse(TargetComposerLogic.isSameBrainstorm(written, "Prepare the client demo"))
        XCTAssertFalse(TargetComposerLogic.isSameBrainstorm(
            written, "Prepare the client demo\nShow the new report.\nThe call is on Friday."),
            "a blank line inside the Intent is the owner's text")
        XCTAssertFalse(TargetComposerLogic.isSameBrainstorm("", ""))
    }
}
