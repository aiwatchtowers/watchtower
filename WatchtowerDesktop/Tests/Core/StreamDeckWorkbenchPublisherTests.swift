import XCTest
import WatchtowerCore

/// What the Stream Deck plugin reads about the open workbench: the stored
/// strings, in the app's preferences.
final class StreamDeckWorkbenchPublisherTests: XCTestCase {
    private var suite = ""
    private var defaults: UserDefaults!

    override func setUpWithError() throws {
        suite = "StreamDeckWorkbenchPublisherTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
    }

    override func tearDown() {
        defaults?.removePersistentDomain(forName: suite)
        super.tearDown()
    }

    private var storedWorkbench: String? {
        defaults.object(forKey: StreamDeckWorkbenchPublisher.workbenchKey) as? String
    }

    private func publisher(atSeconds seconds: TimeInterval = 1_700_000_000.5) -> StreamDeckWorkbenchPublisher {
        StreamDeckWorkbenchPublisher(defaults: defaults) { Date(timeIntervalSince1970: seconds) }
    }

    func testTheKeys() {
        XCTAssertEqual(StreamDeckWorkbenchPublisher.workbenchKey, "streamDeck.workbenchID")
        XCTAssertEqual(StreamDeckWorkbenchPublisher.databaseKey, "streamDeck.workbenchDatabase")
        XCTAssertEqual(StreamDeckWorkbenchPublisher.automationReplyKey, "streamDeck.automationReply")
    }

    func testOpeningStoresTheIDAndTheTime() {
        publisher().opened(workbench: 12)

        XCTAssertEqual(storedWorkbench, "12:1700000000500")
    }

    func testTheSameWorkbenchLaterStoresANewTime() {
        publisher().opened(workbench: 12)

        publisher(atSeconds: 1_700_000_060).opened(workbench: 12)

        XCTAssertEqual(storedWorkbench, "12:1700000060000")
    }

    func testAnotherDatabaseRemovesTheWorkbench() {
        let publisher = publisher()
        publisher.opened(workbench: 12)

        // No stored path yet: the id may be from any database.
        publisher.databaseOpened(path: "/acme/one.db")
        XCTAssertNil(storedWorkbench)
        XCTAssertEqual(defaults.string(forKey: StreamDeckWorkbenchPublisher.databaseKey), "/acme/one.db")

        publisher.opened(workbench: 12)
        publisher.databaseOpened(path: "/acme/one.db")
        XCTAssertEqual(storedWorkbench, "12:1700000000500", "the same database keeps it")

        publisher.databaseOpened(path: "/acme/two.db")
        XCTAssertNil(storedWorkbench)
        XCTAssertEqual(defaults.string(forKey: StreamDeckWorkbenchPublisher.databaseKey), "/acme/two.db")
    }

    func testThePluginsCommandReadsTheStoredForm() throws {
        publisher().opened(workbench: 12)

        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/defaults")
        process.arguments = ["read", suite, StreamDeckWorkbenchPublisher.workbenchKey]
        let output = Pipe()
        process.standardOutput = output
        try process.run()
        let data = output.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()

        XCTAssertEqual(process.terminationStatus, 0)
        XCTAssertEqual(String(data: data, encoding: .utf8), "12:1700000000500\n")
    }
}
