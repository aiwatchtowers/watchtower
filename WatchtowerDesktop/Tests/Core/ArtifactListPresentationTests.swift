import XCTest
@testable import WatchtowerCore

final class ArtifactListPresentationTests: XCTestCase {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)

    private func row(_ kind: String = "document", edited: Bool = false, last: Bool = false, rows: Int? = nil) -> ChatArtifactRow {
        ChatArtifactRow(id: 1, key: "plan", kind: kind, title: "Plan", version: 4, createdAt: now.addingTimeInterval(-125),
                        edited: edited, inLastAnswer: last, rowCount: rows)
    }

    func testTheFirstFactThatAppliesIsTold() {
        XCTAssertEqual(ArtifactListPresentation.fact(row("table", edited: true, last: true, rows: 12)), "edited by you")
        XCTAssertEqual(ArtifactListPresentation.fact(row("table", last: true, rows: 12)), "changed in the last answer")
        XCTAssertEqual(ArtifactListPresentation.fact(row("table", rows: 12)), "12 rows")
        XCTAssertEqual(ArtifactListPresentation.fact(row("table", rows: 1)), "1 row")
        XCTAssertEqual(ArtifactListPresentation.fact(row("table", rows: 0)), "0 rows")
        XCTAssertNil(ArtifactListPresentation.fact(row()))
    }

    func testTheSecondLineNamesTheKind() {
        XCTAssertEqual(ArtifactListPresentation.subtitle(row("table", rows: 12)), "Table · 12 rows")
        XCTAssertEqual(["document", "email", "slack", "event", "code", "html", "new"].map {
            ArtifactListPresentation.subtitle(row($0))
        }, ["Document", "Email draft", "Slack message draft", "Event", "Code", "Page", "Document"])
    }

    func testVersionAndAge() {
        XCTAssertEqual(ArtifactListPresentation.age(row(), now: now), "2m")
        XCTAssertEqual(ArtifactListPresentation.age(row(), now: now.addingTimeInterval(-120)), "just now")
        XCTAssertTrue(ArtifactListPresentation.isNews(row(last: true)))
        XCTAssertFalse(ArtifactListPresentation.isNews(row(edited: true, last: true)), "the owner knows his own edit")
    }

    /// No number without artifacts, and none while they are not read.
    func testCounts() {
        XCTAssertEqual([nil, 0, 1, 4].map(ArtifactListPresentation.buttonTitle), ["Artifacts", "Artifacts", "1 artifact", "4 artifacts"])
        XCTAssertEqual([nil, 0, 1, 4].map(ArtifactListPresentation.backTitle), ["All", "All", "All 1", "All 4"])
    }
}
