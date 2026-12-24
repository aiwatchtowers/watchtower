import XCTest
@testable import WatchtowerCore

final class ArtifactCommentReanchorTests: XCTestCase {
    private let v1 = "Keep the retry budget small.\n\nShip on Friday."

    private func comment(
        _ id: Int64, quote: String, in text: String, version: Int = 1, status: ArtifactComment.Status = .open
    ) throws -> ArtifactComment {
        let anchor = CommentAnchor.make(text: text, range: try XCTUnwrap(text.range(of: quote)), headings: [])
        return ArtifactComment(
            id: id, conversationID: 1, artifactKey: "plan", artifactVersion: version, body: "b",
            anchorQuote: anchor.quote, anchorPrefix: anchor.prefix, anchorSuffix: anchor.suffix,
            anchorHeading: anchor.heading, status: status, createdAt: 0, sentAt: status == .open ? nil : 1
        )
    }

    /// The places over `texts`, stored as v1, v2, … of one branch.
    private func places(_ comments: [ArtifactComment], _ texts: String..., csv: Bool = false) -> [Int64: ArtifactCommentPlace] {
        ArtifactCommentReanchor.places(
            comments, versions: texts.enumerated().map { ArtifactVersionText(version: $0 + 1, csv: csv, text: $1) })
    }

    func testAPassageKeptOnANewerVersionIsLiveThere() throws {
        let v2 = "A new intro.\n\n" + v1
        XCTAssertEqual(places([try comment(1, quote: "retry budget", in: v1)], v1, v2),
                       [1: .live((v2 as NSString).range(of: "retry budget"))])
    }

    func testFoundOnItsOwnVersion() throws {
        XCTAssertEqual(places([try comment(1, quote: "retry budget", in: v1)], v1),
                       [1: .live((v1 as NSString).range(of: "retry budget"))])
    }

    func testOpenAndSentCommentsWhoseQuoteIsGoneAreOutdated() throws {
        let comments = [try comment(1, quote: "retry budget", in: v1),
                        try comment(2, quote: "Ship on Friday", in: v1, status: .sent)]
        XCTAssertEqual(places(comments, v1, "Everything was rewritten."), [1: .outdated, 2: .outdated])
    }

    func testAQuoteThatComesBackStaysOutdated() throws {
        XCTAssertEqual(places([try comment(1, quote: "retry budget", in: v1)], v1, "Rewritten.", v1), [1: .outdated])
    }

    /// Made on v2: v1, which never had the passage, is not asked.
    func testTheWalkStartsAtTheCommentsOwnVersion() throws {
        XCTAssertEqual(places([try comment(1, quote: "retry budget", in: v1, version: 2)], "Rewritten.", v1),
                       [1: .live((v1 as NSString).range(of: "retry budget"))])
    }

    func testResolvedCommentsGetAHighlightAndStoredOutdatedOnesAreNeverRelocated() throws {
        let v2 = "A new intro.\n\n" + v1
        let comments = [try comment(1, quote: "retry budget", in: v1, status: .resolved),
                        try comment(2, quote: "Ship on Friday", in: v1, status: .outdated)]
        let kept = places(comments, v1, v2)
        XCTAssertEqual(kept[1], .live((v2 as NSString).range(of: "retry budget")))
        XCTAssertEqual(kept[2], .outdated, "an outdated comment is not re-attached even though its text is back")
        XCTAssertEqual(places(comments, v1, "Rewritten."), [1: .outdated, 2: .outdated])
    }

    /// Whatever the status, a comment made on a version of another branch has no place here.
    func testACommentOfAnotherBranchIsHidden() throws {
        let comments = [try comment(1, quote: "retry budget", in: v1, version: 2),
                        try comment(2, quote: "retry budget", in: v1, version: 2, status: .outdated),
                        try comment(3, quote: "retry budget", in: v1, version: 2, status: .resolved)]
        let versions = [ArtifactVersionText(version: 1, text: self.v1), ArtifactVersionText(version: 3, text: self.v1)]
        XCTAssertEqual(ArtifactCommentReanchor.places(comments, versions: versions),
                       [1: .hidden, 2: .hidden, 3: .hidden])
        XCTAssertEqual(places(comments), [1: .hidden, 2: .hidden, 3: .hidden], "no version at all")
    }

    /// An old table comment was anchored on raw CSV; it is found in the cells only when `csv` says so.
    func testATableCommentAnchoredOnRawCSVIsFoundInItsCells() throws {
        let raw = "name,owner\nretry,small\nship,friday"
        let cells = "name\nowner\nretry\nsmall\nship\nfriday\n\n"
        let old = [try comment(1, quote: "retry,small", in: raw)]
        XCTAssertEqual(places(old, cells, csv: true), [1: .live((cells as NSString).range(of: "retry\nsmall"))])
        XCTAssertEqual(places(old, cells), [1: .outdated])
        let versions = [ArtifactVersionText(version: 1, csv: true, text: cells), ArtifactVersionText(version: 2, text: raw)]
        XCTAssertEqual(ArtifactCommentReanchor.places(old, versions: versions),
                       [1: .live((raw as NSString).range(of: "retry,small"))], "the key became a document in v2")
    }

    /// Only a comment made on a table was ever anchored on raw CSV: a document's "retry,small" is not a pair of cells.
    func testADocumentsCommentIsNotFoundInTheCellsOfALaterTable() throws {
        let (raw, cells) = ("name,owner\nretry,small", "name\nowner\nretry\nsmall\n\n")
        let quoted = [try comment(1, quote: "retry,small", in: raw)]
        let table = ArtifactVersionText(version: 2, csv: true, text: cells)
        let document = ArtifactVersionText(version: 1, text: raw)
        XCTAssertEqual(ArtifactCommentReanchor.places(quoted, versions: [document, table]), [1: .outdated])
        XCTAssertEqual(ArtifactCommentReanchor.places(quoted, versions: [document, table, ArtifactVersionText(version: 3, text: raw)]),
                       [1: .outdated])
        XCTAssertEqual(places(quoted, cells, cells, csv: true), [1: .live((cells as NSString).range(of: "retry\nsmall"))],
                       "made on a table, found in the next one")
    }
}
