import XCTest
@testable import WatchtowerCore

/// `startDaemon` runs `sync --daemon --detach`, which rejects an unusable
/// config.yaml before the daemon ever opens daemon.log. The CLI's stderr is
/// then the only diagnostic, so the Settings error line must carry it
/// instead of a bare exit code over an empty log.
final class DaemonManagerStartTests: XCTestCase {
    private var scriptPath: String!

    override func tearDownWithError() throws {
        if let scriptPath { try? FileManager.default.removeItem(atPath: scriptPath) }
    }

    private func makeScript(_ body: String) throws -> String {
        let path = FileManager.default.temporaryDirectory
            .appendingPathComponent("daemon-start-\(UUID().uuidString).sh").path
        try Data("#!/bin/sh\n\(body)\n".utf8).write(to: URL(fileURLWithPath: path))
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: path)
        scriptPath = path
        return path
    }

    /// `notRunningSince` (readiness' daemon-down grace): nil before any
    /// status, set by the first "not running", kept across repeated polls,
    /// cleared when the daemon runs.
    @MainActor
    func testNotRunningSinceTracksDownStretch() {
        let manager = DaemonManager()
        XCTAssertNil(manager.notRunningSince)
        manager.isRunning = false
        let since = manager.notRunningSince
        XCTAssertNotNil(since)
        manager.isRunning = false
        XCTAssertEqual(manager.notRunningSince, since, "a repeated poll keeps the first moment")
        manager.isRunning = true
        XCTAssertNil(manager.notRunningSince)
    }

    /// Only a flip is reported: a poll that merely sees the same daemon
    /// again must not clear a restart failure on the banner.
    @MainActor
    func testOnlyFlipsAreReported() {
        let manager = DaemonManager()
        var reports: [Bool] = []
        manager.onRunningChanged = { reports.append($0) }
        manager.isRunning = true
        manager.isRunning = true
        manager.isRunning = false
        manager.isRunning = false
        XCTAssertEqual(reports, [true, false])
    }

    @MainActor
    func testFailedStartSurfacesCLIStderr() async throws {
        let script = try makeScript("echo 'workspace \"acme\" not found in config' >&2\nexit 1")
        let manager = DaemonManager()
        manager.watchtowerPath = script

        await manager.startDaemon()

        XCTAssertFalse(manager.isRunning)
        XCTAssertEqual(
            manager.errorMessage,
            "Failed to start daemon (exit code 1): workspace \"acme\" not found in config"
        )
    }

    /// A CLI that fails silently still reports the exit code — no dangling
    /// colon, no empty detail.
    @MainActor
    func testFailedStartWithoutStderrKeepsBareExitCode() async throws {
        let script = try makeScript("exit 3")
        let manager = DaemonManager()
        manager.watchtowerPath = script

        await manager.startDaemon()

        XCTAssertEqual(manager.errorMessage, "Failed to start daemon (exit code 3)")
    }

    @MainActor
    func testSuccessfulStartClearsError() async throws {
        let script = try makeScript("echo 'ignored noise' >&2\nexit 0")
        let manager = DaemonManager()
        manager.watchtowerPath = script
        manager.errorMessage = "stale"

        await manager.startDaemon()

        XCTAssertTrue(manager.isRunning)
        XCTAssertNil(manager.errorMessage)
    }

    /// A child that writes far more than a pipe buffer (64 KB) to stderr must
    /// not deadlock: the pipe is drained before `waitUntilExit`. Swapping the
    /// two calls hangs this test instead of passing it.
    @MainActor
    func testFailedStartDrainsLargeStderr() async throws {
        let script = try makeScript("head -c 300000 /dev/zero | tr '\\0' 'x' >&2\nexit 1")
        let manager = DaemonManager()
        manager.watchtowerPath = script

        await manager.startDaemon()

        let message = manager.errorMessage ?? ""
        XCTAssertTrue(message.hasPrefix("Failed to start daemon (exit code 1): xxx"), String(message.prefix(60)))
        XCTAssertGreaterThan(message.count, 200_000)
    }

    func testStartFailureMessageTrimsStderr() {
        XCTAssertEqual(
            DaemonManager.startFailureMessage(status: 1, stderr: "  boom \n\n"),
            "Failed to start daemon (exit code 1): boom"
        )
        XCTAssertEqual(
            DaemonManager.startFailureMessage(status: 1, stderr: " \n"),
            "Failed to start daemon (exit code 1)"
        )
    }

    // MARK: - --no-sync

    /// A process factory that records the arguments and runs `true`.
    private static func recording(_ seen: SeenArguments) -> (String, [String]) -> Process {
        { _, arguments in
            seen.value = arguments
            let process = Process()
            process.executableURL = URL(fileURLWithPath: "/usr/bin/true")
            process.standardOutput = FileHandle.nullDevice
            return process
        }
    }

    /// `--detach` exits before the child writes its pid file: a restart ends
    /// only once the daemon shows up, so the next one queued behind it finds
    /// a daemon to stop instead of being refused with "already running".
    func testRestartWaitsForTheNewDaemonsPid() async throws {
        let script = try makeScript("exit 0")
        var reads = 0
        try await DaemonManager.restart(noSync: false, cliPath: script) {
            reads += 1
            return reads < 3 ? nil : 42
        }
        XCTAssertEqual(reads, 3)
    }

    /// Another process starts a daemon after the restart's stop: no failure.
    /// Refused with none running stays one.
    func testRestartRefusedNextToAnotherDaemonIsNoFailure() async throws {
        let script = try makeScript("[ \"$2\" = stop ] && exit 0\necho 'daemon already running (PID 42)' >&2\nexit 1")
        try await DaemonManager.restart(noSync: false, cliPath: script) { 42 }
        do {
            try await DaemonManager.restart(noSync: false, cliPath: script) { nil }
            XCTFail("a refused start with no daemon is a failure")
        } catch {
            XCTAssertEqual(
                error as? DaemonRestartError, .startFailed(status: 1, stderr: "daemon already running (PID 42)\n"))
        }
    }

    /// A daemon that never shows up ends the wait at its bound.
    func testRestartWaitForThePidIsBounded() async throws {
        let script = try makeScript("exit 0")
        var reads = 0
        try await DaemonManager.restart(noSync: false, cliPath: script, upBound: .zero) {
            reads += 1
            return nil
        }
        XCTAssertEqual(reads, 1)
    }

    /// A test that forgot its stand-in must never stop, start or restart the
    /// daemon of the Mac it runs on.
    @MainActor
    func testATestRunNeverReachesTheOwnersDaemon() async {
        XCTAssertNil(DaemonManager.ownerCLIPath())
        let manager = DaemonManager()
        await manager.startDaemon()
        XCTAssertEqual(manager.errorMessage, "watchtower binary not found in PATH")
        do {
            try await DaemonManager.restart()
            XCTFail("a test run restarted the real daemon")
        } catch {
            XCTAssertEqual(error as? DaemonRestartError, .cliNotFound)
        }
    }

    /// The app's start before onboarding finishes (mobile Inbox spec §3).
    func testNoSyncStartPassesTheFlag() async throws {
        let seen = SeenArguments()
        let result = try await DaemonManager.launchDetachedDaemon(
            path: "/usr/bin/true", noSync: true, loginEnvironment: { nil }, processFactory: Self.recording(seen)
        )
        XCTAssertEqual(result.status, 0)
        XCTAssertEqual(seen.value, ["sync", "--daemon", "--detach", "--no-sync"])
    }

    func testDefaultStartHasNoFlag() async throws {
        let defaulted = SeenArguments()
        _ = try await DaemonManager.launchDetachedDaemon(
            path: "/usr/bin/true", loginEnvironment: { nil }, processFactory: Self.recording(defaulted)
        )
        XCTAssertEqual(defaulted.value, ["sync", "--daemon", "--detach"])
        let explicit = SeenArguments()
        _ = try await DaemonManager.launchDetachedDaemon(
            path: "/usr/bin/true", noSync: false, loginEnvironment: { nil }, processFactory: Self.recording(explicit)
        )
        XCTAssertEqual(explicit.value, ["sync", "--daemon", "--detach"])
    }
}

private final class SeenArguments: @unchecked Sendable {
    var value: [String] = []
}
