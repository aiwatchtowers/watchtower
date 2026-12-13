import WatchtowerChatText
import XCTest
@testable import ChatUI

/// The in-memory chips of each composer surface (#2833 D8): kept per key, least recently used evicted.
@MainActor
final class ComposerChipsCacheTests: XCTestCase {
    private func chips(_ text: String) -> ComposerChips {
        var chips = ComposerChips()
        _ = chips.add(.text(text))
        return chips
    }

    func testStoreReadAndRemove() {
        let cache = ComposerChipsCache()
        XCTAssertNil(cache.chips(for: "k"))
        cache.store(chips("a"), for: "k")
        XCTAssertEqual(cache.chips(for: "k"), chips("a"))
        cache.store(chips("b"), for: "k")
        XCTAssertEqual(cache.chips(for: "k"), chips("b"), "a store replaces the entry")
        cache.remove("k")
        XCTAssertNil(cache.chips(for: "k"))
    }

    func testCacheEvictsLeastRecentlyUsed() {
        let cache = ComposerChipsCache(capacity: 2)
        cache.store(chips("a"), for: "a")
        cache.store(chips("b"), for: "b")
        _ = cache.chips(for: "a")
        cache.store(chips("c"), for: "c")
        XCTAssertNil(cache.chips(for: "b"))
        XCTAssertNotNil(cache.chips(for: "a"))
        XCTAssertNotNil(cache.chips(for: "c"))
    }

    func testDefaultCapacityIsThirtyTwo() {
        let cache = ComposerChipsCache()
        for index in 0..<33 { cache.store(chips("\(index)"), for: "\(index)") }
        XCTAssertNil(cache.chips(for: "0"))
        XCTAssertNotNil(cache.chips(for: "1"))
        XCTAssertNotNil(cache.chips(for: "32"))
    }
}
