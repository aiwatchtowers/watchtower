import XCTest
@testable import WatchtowerChatText

final class ArtifactWritingProgressTests: XCTestCase {
    func testSizeTextUnits() {
        XCTAssertEqual(ArtifactWritingProgress.sizeText(bytes: 0), "0 bytes")
        XCTAssertEqual(ArtifactWritingProgress.sizeText(bytes: 1), "1 byte")
        XCTAssertEqual(ArtifactWritingProgress.sizeText(bytes: 999), "999 bytes")
        XCTAssertEqual(ArtifactWritingProgress.sizeText(bytes: 1000), "1 KB")
        XCTAssertEqual(ArtifactWritingProgress.sizeText(bytes: 34_400), "34 KB")
        XCTAssertEqual(ArtifactWritingProgress.sizeText(bytes: 999_499), "999 KB")
        XCTAssertEqual(ArtifactWritingProgress.sizeText(bytes: 999_500), "1.0 MB")
        XCTAssertEqual(ArtifactWritingProgress.sizeText(bytes: 1_240_000), "1.2 MB")
    }

    func testSizeCountsUTF8AndACutSizeIsAFloor() {
        let live = ArtifactWritingProgress(content: String(repeating: "é", count: 1000), isCut: false)
        XCTAssertEqual(live.byteCount, 2000)
        XCTAssertEqual(live.sizeLabel, "2 KB")
        let cut = ArtifactWritingProgress(content: String(repeating: "a", count: 12_000), isCut: true)
        XCTAssertEqual(cut.sizeLabel, "12 KB+")
    }
}
