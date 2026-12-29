import Darwin
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// `GracefulCLIRunner` over `/bin/sh` children.
final class GracefulCLIRunnerTests: XCTestCase {
    private let bounds = HandOpenedSleeps()

    /// A cancelled run's child, until the test saw it end.
    private var group: pid_t = 0

    override func tearDown() {
        if group > 0 { _ = killpg(group, SIGKILL) }
        super.tearDown()
    }

    private func runner(_ binary: String = "/bin/sh") -> GracefulCLIRunner {
        let bounds = bounds
        return GracefulCLIRunner(stream: ProcessCLILineStream(
            binaryPath: binary, stopGrace: CLIStopGrace(bound: GracefulCLIRunner.stopBound) { _ in await bounds.sleep() }
        ) { ["PATH": "/usr/bin:/bin"] })
    }

    func testOutputAndInput() async throws {
        let out = try await runner().run(args: ["-c", "printf '{\\n}\\n'"])
        XCTAssertEqual(String(data: out, encoding: .utf8), "{\n}")
        let echoed = try await runner().run(args: ["-c", "cat"], stdin: Data("text".utf8))
        XCTAssertEqual(String(data: echoed, encoding: .utf8), "text")
    }

    /// A line on stderr with exit 0 is no failure; a non-zero exit is one,
    /// with Go's sentence.
    func testFailureCarriesTheReason() async throws {
        _ = try await runner().run(args: ["-c", "echo careful >&2"])
        do {
            _ = try await runner().run(args: ["-c", "echo why >&2; exit 3"])
            XCTFail("a non-zero exit throws")
        } catch let CLIRunnerError.nonZeroExit(code, stderr) {
            XCTAssertEqual(code, 3)
            XCTAssertEqual(stderr, "why")
        }
    }

    /// A cancelled call returns only once the child ended its work. The child
    /// goes on when told to, after the stop was sent, so a stop that never
    /// arrived reads "missed".
    func testACancelledRunWaitsForTheChild() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("graceful-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let mark = dir.appendingPathComponent("mark"), up = dir.appendingPathComponent("up"), go = dir.appendingPathComponent("go")
        for pipe in [up, go] { XCTAssertEqual(mkfifo(pipe.path, 0o600), 0) }
        let runner = runner("/usr/bin/perl")
        // Open for both ends, so nothing here waits for a child that never
        // comes: a run that ends without one writes an empty line instead.
        let started = try FileHandle(forUpdating: up)
        let ended = Flag()
        let run = Task {
            defer {
                ended.set()
                try? started.write(contentsOf: Data("\n".utf8))
            }
            return try await runner.run(args: ["-e", PoliteChild.untilToldToGoOn, mark.path, up.path, go.path])
        }
        // A test that fails half-way: the child is stopped, its bound is over.
        defer { run.cancel(); bounds.open() }
        let line = await Task.detached { started.availableData }.value
        group = try XCTUnwrap(pid_t(String(bytes: line, encoding: .utf8)?.trimmingCharacters(in: .newlines) ?? ""), "the child started")
        run.cancel()
        let asked = await metWithinTurns { [bounds] in bounds.callCount == 1 }
        guard asked else { return XCTFail("the child was not asked to stop") }
        XCTAssertFalse(ended.isSet, "the child is still at work")
        let gate = try FileHandle(forWritingTo: go)
        try gate.write(contentsOf: Data("go\n".utf8))
        try gate.close()
        do {
            _ = try await run.value
            XCTFail("a cancelled run throws")
        } catch is CancellationError {
            XCTAssertEqual(try String(contentsOf: mark, encoding: .utf8), "finished\n")
            group = 0
        }
    }

    /// Commands that reach the model keep their one checked way in.
    func testAModelCommandIsRefused() async {
        do {
            _ = try await runner().run(args: ["ask", "hello"])
            XCTFail("refused")
        } catch CLIRunnerError.modelCommandNeedsOrigin {
            // Refused before a child starts.
        } catch {
            XCTFail("it was started: \(error)")
        }
    }
}

private final class Flag: @unchecked Sendable {
    private let lock = NSLock()
    private var value = false

    var isSet: Bool {
        lock.lock(); defer { lock.unlock() }
        return value
    }

    func set() {
        lock.lock(); defer { lock.unlock() }
        value = true
    }
}
