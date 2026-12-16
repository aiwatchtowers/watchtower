import Foundation
import XCTest
@testable import WatchtowerCore

/// Go↔Swift dual path: the session host socket and workspace scope are
/// computed by both `internal/sessionhost/paths.go` and `SessionHostPaths`;
/// both read `internal/sessionhost/testdata/paths.json`.
final class SessionHostPathsFixtureTests: XCTestCase {
    private struct Fixture: Decodable {
        struct Socket: Decodable {
            let bundleID: String
            let tempDir: String
            let want: String
            enum CodingKeys: String, CodingKey {
                case bundleID = "bundle_id"
                case tempDir = "temp_dir"
                case want
            }
        }
        struct Scope: Decodable {
            let dbPath: String
            let want: String
            enum CodingKeys: String, CodingKey {
                case dbPath = "db_path"
                case want
            }
        }
        /// Machine-dependent: scope(dbPath) == scope(home + homeSuffix).
        struct Home: Decodable {
            let dbPath: String
            let homeSuffix: String
            enum CodingKeys: String, CodingKey {
                case dbPath = "db_path"
                case homeSuffix = "home_suffix"
            }
        }
        /// The darwin host socket folder (#3134): the per-user temp folder,
        /// whatever TMPDIR says; `/tmp` without one.
        struct HostDir: Decodable {
            let userTemp: String
            let tmpdir: String
            let want: String
            enum CodingKeys: String, CodingKey {
                case userTemp = "user_temp"
                case tmpdir
                case want
            }
        }
        /// The earlier host sockets a reader also asks (#3134).
        struct Legacy: Decodable {
            let bundleID: String
            let primary: String
            let processTemp: String
            let want: [String]
            enum CodingKeys: String, CodingKey {
                case bundleID = "bundle_id"
                case primary
                case processTemp = "process_temp"
                case want
            }
        }
        let socket: [Socket]
        let scope: [Scope]
        let home: [Home]
        let hostDir: [HostDir]
        let legacy: [Legacy]
        enum CodingKeys: String, CodingKey {
            case socket, scope, home, legacy
            case hostDir = "host_dir"
        }
    }

    func testGoAndSwiftAgreeOnSocketAndScope() throws {
        let url = URL(fileURLWithPath: #filePath) // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("internal/sessionhost/testdata/paths.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        XCTAssertFalse(fixture.socket.isEmpty)
        XCTAssertFalse(fixture.scope.isEmpty)
        for c in fixture.socket {
            XCTAssertEqual(SessionHostPaths.socketPath(bundleID: c.bundleID, tempDir: c.tempDir), c.want, c.tempDir)
        }
        for c in fixture.scope {
            XCTAssertEqual(SessionHostPaths.scope(databasePath: c.dbPath), c.want, c.dbPath)
        }
        XCTAssertFalse(fixture.hostDir.isEmpty)
        for c in fixture.hostDir {
            // TMPDIR is in the case to show it does not decide: Swift never reads it here.
            XCTAssertEqual(SessionHostPaths.hostSocketDir(userTempDir: c.userTemp.isEmpty ? nil : c.userTemp), c.want, c.tmpdir)
        }
        XCTAssertFalse(fixture.legacy.isEmpty)
        for c in fixture.legacy {
            XCTAssertEqual(SessionHostPaths.legacySocketPaths(bundleID: c.bundleID, primary: c.primary, processTempDir: c.processTemp),
                           c.want, "\(c.primary) \(c.processTemp)")
        }
        XCTAssertFalse(fixture.home.isEmpty)
        for c in fixture.home {
            XCTAssertEqual(SessionHostPaths.scope(databasePath: c.dbPath),
                           SessionHostPaths.scope(databasePath: NSHomeDirectory() + c.homeSuffix), c.dbPath)
        }
    }

    /// The app's host socket is in the per-user temp folder `getconf
    /// DARWIN_USER_TEMP_DIR` names (the Go twin's oracle too), never in
    /// TMPDIR: a client without TMPDIR reaches the same host (#3134).
    func testHostSocketIsInThePerUserTempFolder() throws {
        let getconf = Process()
        getconf.executableURL = URL(fileURLWithPath: "/usr/bin/getconf")
        getconf.arguments = ["DARWIN_USER_TEMP_DIR"]
        let out = Pipe()
        getconf.standardOutput = out
        try getconf.run()
        getconf.waitUntilExit()
        let dir = try XCTUnwrap(String(bytes: out.fileHandleForReading.readDataToEndOfFile(), encoding: .utf8))
            .trimmingCharacters(in: .whitespacesAndNewlines)
        XCTAssertFalse(dir.isEmpty)
        XCTAssertEqual(SessionHostPaths.userTempDir(), dir)
        XCTAssertEqual(SessionHostPaths.hostSocketPath(bundleID: "com.example.test"),
                       SessionHostPaths.socketPath(bundleID: "com.example.test", tempDir: dir))
    }

    /// `socketListens`: no file and a stale file (nothing listens) are
    /// false; a listening socket is true.
    /// Two spellings of one folder (`/tmp` and `/private/tmp`) are one host:
    /// the primary is never asked again as an earlier host.
    func testLegacySocketsResolveFolderSymlinks() throws {
        let fm = FileManager.default
        let real = try fm.url(for: .itemReplacementDirectory, in: .userDomainMask,
                              appropriateFor: fm.temporaryDirectory, create: true)
        defer { try? fm.removeItem(at: real) }
        let alias = real.deletingLastPathComponent().appendingPathComponent("alias-\(UUID().uuidString)")
        try fm.createSymbolicLink(at: alias, withDestinationURL: real)
        defer { try? fm.removeItem(at: alias) }
        let primary = SessionHostPaths.socketPath(bundleID: "com.watchtower.desktop", tempDir: real.path)
        let got = SessionHostPaths.legacySocketPaths(bundleID: "com.watchtower.desktop", primary: primary,
                                                     processTempDir: alias.path)
        XCTAssertEqual(got, [SessionHostPaths.socketPath(bundleID: "com.watchtower.desktop", tempDir: "/tmp")])
    }

    func testSocketListens() throws {
        let dir = try FileManager.default.url(for: .itemReplacementDirectory, in: .userDomainMask,
                                              appropriateFor: FileManager.default.temporaryDirectory, create: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("l.sock").path
        XCTAssertFalse(SessionHostPaths.socketListens(path), "no file")

        let fd = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
        XCTAssertGreaterThanOrEqual(fd, 0)
        var address = sockaddr_un()
        address.sun_family = sa_family_t(AF_UNIX)
        address.sun_len = UInt8(MemoryLayout<sockaddr_un>.size)
        let bytes = Array(path.utf8)
        withUnsafeMutableBytes(of: &address.sun_path) { raw in
            raw.copyBytes(from: bytes)
            raw[bytes.count] = 0
        }
        let bound = withUnsafePointer(to: &address) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { Darwin.bind(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) }
        }
        XCTAssertEqual(bound, 0)
        XCTAssertEqual(Darwin.listen(fd, 4), 0)
        XCTAssertTrue(SessionHostPaths.socketListens(path), "a listening host")
        XCTAssertFalse(SessionHostPaths.socketListens(path, owner: getuid() + 1),
                       "another user's socket is never our host")
        let link = dir.appendingPathComponent("link.sock").path
        XCTAssertEqual(symlink(path, link), 0)
        XCTAssertTrue(SessionHostPaths.socketListens(link), "our own link is followed")
        let dangling = dir.appendingPathComponent("dangling.sock").path
        XCTAssertEqual(symlink(dir.appendingPathComponent("gone.sock").path, dangling), 0)
        XCTAssertFalse(SessionHostPaths.socketListens(dangling), "a dangling link leads to no socket")
        let loop = dir.appendingPathComponent("loop.sock").path
        XCTAssertEqual(symlink(loop, loop), 0)
        XCTAssertFalse(SessionHostPaths.socketListens(loop), "a link loop leads to no socket")
        let plain = dir.appendingPathComponent("plain").path
        XCTAssertTrue(FileManager.default.createFile(atPath: plain, contents: nil))
        let throughFile = dir.appendingPathComponent("through.sock").path
        XCTAssertEqual(symlink(plain + "/s.sock", throughFile), 0)
        XCTAssertFalse(SessionHostPaths.socketListens(throughFile), "a link through a plain file leads to no socket")
        if geteuid() != 0 { // root traverses a mode-0 folder
            let locked = dir.appendingPathComponent("locked")
            try FileManager.default.createDirectory(at: locked, withIntermediateDirectories: false)
            XCTAssertEqual(chmod(locked.path, 0), 0)
            defer { _ = chmod(locked.path, 0o700) }
            let unreadable = dir.appendingPathComponent("unreadable.sock").path
            XCTAssertEqual(symlink(locked.appendingPathComponent("s.sock").path, unreadable), 0)
            XCTAssertTrue(SessionHostPaths.socketListens(unreadable), "our link to a place we cannot read may be a host")
            XCTAssertFalse(SessionHostPaths.socketListens(unreadable, owner: getuid() + 1),
                           "another user's link is no host whatever it leads to")
        }
        Darwin.close(fd)
        XCTAssertTrue(FileManager.default.fileExists(atPath: path), "the stale file stays")
        XCTAssertFalse(SessionHostPaths.socketListens(path), "a stale file: nothing listens")
    }
}
