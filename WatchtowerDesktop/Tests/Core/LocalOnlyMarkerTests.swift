import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The marker beside config.yaml that On This Mac Only was on, as Go keeps it
/// (`internal/config/local_only_marker.go`): both judge the files of
/// `internal/config/testdata/local_only_marker.json`. Every file here is one
/// the process has not read before, so it stands for an app that starts now.
final class LocalOnlyMarkerTests: XCTestCase {
    private struct Table: Decodable {
        struct Case: Decodable {
            let name: String
            let config: String?
            let marked: [LocalOnlySettings.Source]
            let unmarked: [LocalOnlySettings.Source]
            let on: Bool
            let folder: Bool? // swiftlint:disable:this discouraged_optional_boolean
        }
        let config: String
        let marker: String
        let cases: [Case]
    }

    private func table() throws -> Table {
        let fixture = URL(fileURLWithPath: #filePath)   // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()                 // repo root
            .appendingPathComponent("internal/config/testdata/local_only_marker.json")
        return try JSONDecoder().decode(Table.self, from: Data(contentsOf: fixture))
    }

    /// A config file of its own; nil = there is none.
    private func newFile(_ body: String?, marked: Bool = false, folder: Bool = false) throws -> String {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("local-only-marker-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("config.yaml").path
        if let body { try LocalOnlyConfigFile.write(body, to: path) }
        if folder { try FileManager.default.createDirectory(atPath: path, withIntermediateDirectories: false) }
        if marked { try LocalOnlyConfigFile.write("", to: LocalOnlyMarker.path(for: path)) }
        return path
    }

    func testWhatANewProcessKeepsHere() throws {
        let table = try table()
        XCTAssertEqual(LocalOnlyMarker.path(for: table.config), table.marker)
        XCTAssertFalse(table.cases.isEmpty)
        for item in table.cases {
            let plain = try newFile(item.config, folder: item.folder ?? false)
            XCTAssertEqual(LocalOnlySettings.current(configPath: plain).ticked, item.unmarked, "\(item.name), no marker")
            XCTAssertEqual(LocalOnlyMarker.exists(for: plain), item.on, "\(item.name), no marker")

            let marked = try newFile(item.config, marked: true, folder: item.folder ?? false)
            XCTAssertEqual(LocalOnlySettings.current(configPath: marked).ticked, item.marked, "\(item.name), marker")
            XCTAssertTrue(LocalOnlyMarker.exists(for: marked), "\(item.name): no reader removes it")
        }
    }

    /// Whatever stands at the marker's path, or keeps it from being looked at,
    /// counts as the marker.
    func testAnythingAtItsPathHolds() throws {
        let lost = "active_workspace: acme\n"
        let folder = try newFile(lost)
        try FileManager.default.createDirectory(atPath: LocalOnlyMarker.path(for: folder), withIntermediateDirectories: false)
        XCTAssertEqual(LocalOnlySettings.current(configPath: folder), .everything, "a folder")

        let link = try newFile(lost)
        try FileManager.default.createSymbolicLink(atPath: LocalOnlyMarker.path(for: link), withDestinationPath: "nowhere")
        XCTAssertEqual(LocalOnlySettings.current(configPath: link), .everything, "a broken symlink")

        // The marker's name is too long, the file's is not: lstat fails.
        let dir = (try newFile(nil) as NSString).deletingLastPathComponent
        let long = (dir as NSString).appendingPathComponent(String(repeating: "c", count: 250))
        try LocalOnlyConfigFile.write(lost, to: long)
        XCTAssertEqual(LocalOnlySettings.current(configPath: long), .everything, "lstat fails")
    }

    func testTheMarkerIsAnEmptyPrivateFile() throws {
        let path = try newFile(LocalOnlyConfigFile.on("slack"))
        _ = LocalOnlySettings.current(configPath: path)
        let attributes = try FileManager.default.attributesOfItem(atPath: LocalOnlyMarker.path(for: path))
        XCTAssertEqual(attributes[.posixPermissions] as? Int, 0o600)
        XCTAssertEqual(attributes[.size] as? Int, 0)
    }

    /// The app read "on", then somebody turned the switch off: the file is read
    /// again under the lock.
    func testAReaderLateByAnOffWritesNothing() throws {
        let off = LocalOnlyConfigFile.on("slack").replacingOccurrences(of: "true", with: "false")
        for body in [off, "ai:\n", "ai: [broken\n", nil] {
            let path = try newFile(body)
            try LocalOnlyMarker.keep(for: path)
            XCTAssertFalse(LocalOnlyMarker.exists(for: path), body ?? "missing")
        }
    }

    /// A read never waits for a writer, and never fails one of the app.
    func testWhileSomebodyWritesTheNextReadDoesIt() throws {
        let path = try newFile(LocalOnlyConfigFile.on("slack"))
        try ConfigFileLock.withLock(configPath: path) { _ in
            XCTAssertEqual(LocalOnlySettings.current(configPath: path).ticked, [.slack])
            XCTAssertFalse(LocalOnlyMarker.exists(for: path))
        }
        _ = LocalOnlySettings.current(configPath: path)
        XCTAssertTrue(LocalOnlyMarker.exists(for: path))
    }

    func testReadingOnDoesNotFailWithoutTheMarker() throws {
        let path = try newFile(LocalOnlyConfigFile.on("slack"))
        // It cannot be opened as a file.
        try FileManager.default.createDirectory(atPath: ConfigFileLock.lockPath(for: path), withIntermediateDirectories: false)
        XCTAssertThrowsError(try LocalOnlyMarker.keep(for: path))
        XCTAssertEqual(LocalOnlySettings.current(configPath: path).ticked, [.slack])
        XCTAssertFalse(LocalOnlyMarker.exists(for: path))
    }
}
