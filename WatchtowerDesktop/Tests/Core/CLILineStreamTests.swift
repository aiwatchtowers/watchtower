import Darwin
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The real `ProcessCLILineStream` over `/bin/sh` children. Every group a test
/// starts is killed in teardown, whatever the test's outcome.
final class CLILineStreamTests: XCTestCase {
    private var groups: [pid_t] = []

    override func tearDown() {
        // Groups a passing test confirmed gone were dropped; what is left is a
        // failing test's, killed here whatever its state.
        groups.forEach { _ = killpg($0, SIGKILL) }
        groups = []
        super.tearDown()
    }

    private let shell = ProcessCLILineStream(binaryPath: "/bin/sh") { ["PATH": "/usr/bin:/bin"] }

    private func collect(_ stream: AsyncThrowingStream<String, Error>) async -> (lines: [String], error: Error?) {
        var lines: [String] = []
        do {
            for try await line in stream { lines.append(line) }
            return (lines, nil)
        } catch {
            return (lines, error)
        }
    }

    func testLinesThenCleanExit() async {
        let result = await collect(shell.lines(args: ["-c", "echo one; printf 'two\\nthree'"], stdin: nil))
        XCTAssertEqual(result.lines, ["one", "two", "three"])
        XCTAssertNil(result.error)
    }

    func testStdinFedAndClosed() async {
        // `cat` ends only on EOF: the stream finishing proves stdin was closed.
        let result = await collect(shell.lines(args: ["-c", "cat"], stdin: Data("secret-token\nsecond\n".utf8)))
        XCTAssertEqual(result.lines, ["secret-token", "second"])
        XCTAssertNil(result.error)
    }

    func testStdinEOFWithoutInput() async {
        let result = await collect(shell.lines(args: ["-c", "cat; echo done"], stdin: nil))
        XCTAssertEqual(result.lines, ["done"])
    }

    func testNonZeroExitThrowsAfterLines() async {
        let result = await collect(shell.lines(args: ["-c", "echo partial; echo why >&2; exit 3"], stdin: nil))
        XCTAssertEqual(result.lines, ["partial"])
        guard case let .nonZeroExit(code, stderr)? = result.error as? CLIRunnerError else {
            return XCTFail("expected nonZeroExit, got \(String(describing: result.error))")
        }
        XCTAssertEqual(code, 3)
        XCTAssertEqual(stderr, "why")
    }

    func testLaunchFailureThrows() async {
        let missing = ProcessCLILineStream(binaryPath: "/nonexistent/watchtower") { [:] }
        let result = await collect(missing.lines(args: [], stdin: nil))
        guard case .launchFailed? = result.error as? CLIRunnerError else {
            return XCTFail("expected launchFailed, got \(String(describing: result.error))")
        }
    }

    func testSessionWritesInOrder() async {
        let session = shell.session(args: ["-c", "read a; echo got-$a; read b; echo got-$b"])
        session.write(Data("x\n".utf8))
        session.write(Data("y\n".utf8))
        let result = await collect(session.lines)
        XCTAssertEqual(result.lines, ["got-x", "got-y"])
    }

    func testCancelKillsProcessGroup() async throws {
        let session = shell.session(args: ["-c", "echo $$; sleep 1000 & echo $!; wait"])
        let pids = AsyncStream.makeStream(of: pid_t.self)
        let consumer = Task {
            for try await line in session.lines {
                if let pid = pid_t(line) { pids.continuation.yield(pid) }
            }
        }
        var iterator = pids.stream.makeAsyncIterator()
        let first = await iterator.next(), second = await iterator.next()
        let leader = try XCTUnwrap(first)
        groups.append(leader)
        let sleeper = try XCTUnwrap(second)
        XCTAssertTrue(Self.isRunning(sleeper))

        consumer.cancel()
        await session.waitForExit()

        // The stream ends only after stdout's EOF, which the sleeper (holding
        // the pipe) gives only once it has exited: both are gone, not running.
        XCTAssertFalse(Self.isRunning(leader))
        XCTAssertFalse(Self.isRunning(sleeper))
        forgetIfGone(leader, members: [leader, sleeper])
    }

    func testTerminateKillsProcessGroup() async throws {
        let session = shell.session(args: ["-c", "echo $$; sleep 1000 & wait"])
        var iterator = session.lines.makeAsyncIterator()
        let line = try await iterator.next()
        let leader = try XCTUnwrap(line.flatMap { pid_t($0) })
        groups.append(leader)
        session.terminate()
        await session.waitForExit()
        XCTAssertFalse(Self.isRunning(leader))
        // The stream ended on stdout's EOF: the sleeper holding it is gone too.
        forgetIfGone(leader, members: [leader])
    }

    // MARK: Graceful stop

    private func polite(_ bounds: HandOpenedSleeps, _ binary: String = "/bin/sh") -> ProcessCLILineStream {
        ProcessCLILineStream(binaryPath: binary, stopGrace: CLIStopGrace(bound: .seconds(10)) { _ in await bounds.sleep() }) {
            ["PATH": "/usr/bin:/bin"]
        }
    }

    private func leader(of session: any CLILineSession) async throws -> pid_t {
        var iterator = session.lines.makeAsyncIterator()
        let line = try await iterator.next()
        let pid = try XCTUnwrap(line.flatMap { pid_t($0) })
        groups.append(pid)
        return pid
    }

    /// The child is asked, finishes its work and is not killed; its bound
    /// timer goes with it. The child also ends on its stdin's EOF, sent after
    /// the stop: a stop that never arrived reads "missed" instead of waiting
    /// for ever.
    func testAGracefulStopLetsTheChildFinish() async throws {
        let mark = FileManager.default.temporaryDirectory.appendingPathComponent("graceful-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: mark) }
        let bounds = HandOpenedSleeps()
        let session = polite(bounds, "/usr/bin/perl").session(args: ["-e", PoliteChild.untilEOF, mark.path])
        let pid = try await leader(of: session)
        session.terminate()
        session.terminate() // a second SIGTERM would kill a Go verb outright
        session.closeInput()
        await session.waitForExit()
        XCTAssertEqual(try? String(contentsOf: mark, encoding: .utf8), "finished\n")
        await bounds.untilCancelled(bounds.callCount)
        XCTAssertLessThanOrEqual(bounds.callCount, 1, "one stop, one bound")
        forgetIfGone(pid, members: [pid])
    }

    /// The spawn runs on a dispatch worker, whose own mask blocks SIGTERM: a
    /// child that inherited it would never hear the stop, nor would its git.
    func testAPolitelyStoppedChildStartsWithNoSignalBlocked() async {
        let result = await collect(polite(HandOpenedSleeps(), "/usr/bin/perl").lines(args: ["-e", PoliteChild.blockedSignals], stdin: nil))
        XCTAssertEqual(result.lines, ["blocked:"])
        XCTAssertNil(result.error)
    }

    func testAChildThatIgnoresTheStopIsKilledAfterTheBound() async throws {
        let bounds = HandOpenedSleeps()
        let session = polite(bounds).session(args: ["-c", "trap '' TERM; echo $$; while :; do sleep 1000; done"])
        let pid = try await leader(of: session)
        session.terminate()
        await bounds.untilCalled(1)
        XCTAssertTrue(Self.isRunning(pid), "it is given its time")
        bounds.open()
        await session.waitForExit()
        XCTAssertFalse(Self.isRunning(pid))
        forgetIfGone(pid, members: [pid])
    }

    /// Stopped before the child exists: it is never started.
    func testAGracefulStopBeforeTheStartStartsNothing() async {
        let mark = FileManager.default.temporaryDirectory.appendingPathComponent("graceful-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: mark) }
        let environment = HandOpenedSleeps()
        let stream = ProcessCLILineStream(binaryPath: "/bin/sh", stopGrace: CLIStopGrace(bound: .seconds(10)) { _ in }) {
            await environment.sleep()
            return ["PATH": "/usr/bin:/bin"]
        }
        let session = stream.session(args: ["-c", "echo ran > \"$1\"", "sh", mark.path])
        session.terminate()
        environment.open()
        await session.waitForExit()
        XCTAssertFalse(FileManager.default.fileExists(atPath: mark.path))
    }

    func testFailedPipeClosesEarlierPipes() throws {
        var made: [Int32] = []
        var calls = 0
        struct NoPipe: Error {}
        XCTAssertThrowsError(try SpawnedChild.start(path: "/bin/sh", args: ["-c", "true"], environment: [:]) {
            calls += 1
            guard calls < 2 else { throw NoPipe() }
            let pair = try SpawnedChild.pipePair()
            made += [pair.read, pair.write]
            return pair
        })
        XCTAssertEqual(calls, 2)
        XCTAssertEqual(made.count, 2)
        for fd in made {
            XCTAssertEqual(fcntl(fd, F_GETFD), -1, "fd \(fd) still open")
            XCTAssertEqual(errno, EBADF)
        }
    }

    /// #3572: pipe ends numbered `OPEN_MAX` and above still reach the child.
    func testPipesAboveOpenMaxReachTheChild() throws {
        let limit = try HighDescriptors()
        defer { limit.release() }
        let child = try SpawnedChild.start(
            path: "/bin/sh", args: ["-c", "read -r line; echo \"got $line\"; echo oops >&2; exit 3"], environment: [:]
        ) {
            let pair = try SpawnedChild.pipePair()
            return (try HighDescriptors.raise(pair.read), try HighDescriptors.raise(pair.write))
        }
        let stdin = FileHandle(fileDescriptor: child.stdinFD, closeOnDealloc: true)
        let stdout = FileHandle(fileDescriptor: child.stdoutFD, closeOnDealloc: true)
        let stderr = FileHandle(fileDescriptor: child.stderrFD, closeOnDealloc: true)
        // A child without its stdin is gone already: the write may fail, the asserts tell.
        try? stdin.write(contentsOf: Data("hello\n".utf8))
        try stdin.close()
        XCTAssertEqual(String(bytes: stdout.readDataToEndOfFile(), encoding: .utf8), "got hello\n")
        XCTAssertEqual(String(bytes: stderr.readDataToEndOfFile(), encoding: .utf8), "oops\n")
        var status: Int32 = 0
        XCTAssertEqual(waitpid(child.pid, &status, 0), child.pid)
        XCTAssertEqual(status >> 8, 3)
    }

    /// A descriptor the child cannot get fails the spawn and closes every pipe.
    func testARefusedDescriptorThrowsAndClosesThePipes() {
        var made: [Int32] = []
        XCTAssertThrowsError(try SpawnedChild.start(path: "/bin/sh", args: ["-c", "true"], environment: [:]) {
            let pair = try SpawnedChild.pipePair()
            made += [pair.read, pair.write]
            guard made.count == 4 else { return pair }
            close(pair.write)
            return (pair.read, -1)
        }) { error in
            XCTAssertEqual((error as? SpawnedChild.SpawnError)?.code, EBADF)
        }
        XCTAssertEqual(made.count, 6)
        for fd in made { XCTAssertEqual(fcntl(fd, F_GETFD), -1, "fd \(fd) still open") }
    }

    /// Drops `group` from teardown's kill list once none of its known members
    /// runs: its id may be recycled from here on.
    private func forgetIfGone(_ group: pid_t, members: [pid_t]) {
        guard !members.contains(where: Self.isRunning) else { return }
        groups.removeAll { $0 == group }
    }

    /// Alive and not a zombie (a zombie has exited; only its parent's reap is left).
    private static func isRunning(_ pid: pid_t) -> Bool {
        var info = kinfo_proc()
        var size = MemoryLayout<kinfo_proc>.stride
        var mib: [Int32] = [CTL_KERN, KERN_PROC, KERN_PROC_PID, pid]
        guard sysctl(&mib, u_int(mib.count), &info, &size, nil, 0) == 0, size > 0 else { return false }
        // A killed process closes its files (so the stream sees EOF) while it is
        // still exiting and not yet a zombie; under load that window is long.
        if info.kp_proc.p_flag & P_WEXIT != 0 { return false }
        return Int32(info.kp_proc.p_stat) != SZOMB
    }
}
