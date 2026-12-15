import XCTest
@testable import WatchtowerChatText

/// A link chip's short name (#2833 §4.1, ask #2379): `host › path tail`.
final class LinkLabelTests: XCTestCase {
    func testCases() throws {
        XCTAssertEqual(LinkLabel.make("https://www.example.com/acme/watchtower/pull/1169"), "example.com › pull/1169")
        XCTAssertEqual(LinkLabel.make("https://example.com/acme/watchtower/pull/1169/files#diff-3f2a"), "example.com › pull/1169")
        XCTAssertEqual(LinkLabel.make("https://example.com/docs/guide/?q=1#top"), "example.com › guide")
        XCTAssertEqual(LinkLabel.make("http://example.com/1169"), "example.com › 1169")
        XCTAssertEqual(LinkLabel.make("https://example.com/blog/2024/05/my-post"), "example.com › my-post")
        XCTAssertEqual(LinkLabel.make("https://example.com"), "example.com")
        XCTAssertEqual(LinkLabel.make("https://example.com/"), "example.com")
        XCTAssertNil(LinkLabel.make("ftp://example.com/a"))
        XCTAssertNil(LinkLabel.make("example.com/a"))
        XCTAssertNil(LinkLabel.make("https:///a"))
        let capped = try XCTUnwrap(LinkLabel.make("https://example.com/" + String(repeating: "a", count: 60)))
        XCTAssertEqual(capped.count, 40)
        XCTAssertTrue(capped.hasSuffix("…"))
    }
}
