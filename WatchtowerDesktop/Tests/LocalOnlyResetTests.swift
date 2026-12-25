import ChatUI
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// "Remove everything" removes the marker of On This Mac Only with the config
/// folder, so an install that starts over is not held back.
@MainActor
final class LocalOnlyResetTests: XCTestCase {
    func testRemoveEverythingRemovesTheMarker() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("local-only-reset-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: root) }
        let dirs = ["config", "data", "home"].map { root.appendingPathComponent($0) }
        for dir in dirs { try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true) }
        let path = dirs[0].appendingPathComponent("config.yaml").path
        try LocalOnlyConfigFile.write(LocalOnlyConfigFile.on("slack"), to: path)
        _ = LocalOnlySettings.current(configPath: path)
        XCTAssertTrue(LocalOnlyMarker.exists(for: path))

        let suite = "local-only-reset-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        DataSettings.removeEverything(
            configDir: dirs[0].path, dataDir: dirs[1].path, readingPlaces: ChatReadingPlaceStores(defaults: defaults), home: dirs[2].path
        ) { _ in }
        XCTAssertFalse(LocalOnlyMarker.exists(for: path))

        // The app reads the setting once more before it quits.
        _ = LocalOnlySettings.current(configPath: path)
        XCTAssertFalse(FileManager.default.fileExists(atPath: dirs[0].path))
    }
}
