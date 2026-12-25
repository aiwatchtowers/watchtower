import Darwin
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The code-navigation child process: utility QoS, its own process group
/// (a kill takes its children too), stderr kept, always reaped; and
/// `CodeSearchRun` on top of it (cancel = kill, no callback).
@MainActor
final class CodeCLIProcessTests: XCTestCase {
    private var stub: CodeCLIStub!

    override func setUp() async throws {
        stub = try CodeCLIStub()
    }

    override func tearDown() async throws {
        await stub.assertAllGroupsReaped()
        stub.remove()
    }

    private func shell(_ script: String) throws -> CodeCLIProcess {
        try CodeCLIProcess.launch(executable: "/bin/sh", arguments: ["-c", script], environment: ["PATH": "/usr/bin:/bin"])
    }

    func testStdinStdoutStderrAndExitStatus() async throws {
        let process = try shell("read -r line; echo \"got $line\"; echo oops >&2; exit 3")
        process.sendLine("hello")
        var out = Data()
        for await chunk in process.output { out += chunk }
        let exit = await process.exitStatus
        XCTAssertEqual(String(bytes: out, encoding: .utf8), "got hello\n")
        XCTAssertEqual(exit, CodeCLIProcess.Exit(status: 3, signaled: false, stderr: "oops\n"))
        XCTAssertEqual(exit.failureMessage(command: "code index"), "oops")
    }

    /// #3572: pipe ends numbered `OPEN_MAX` and above still reach the child.
    /// The dup2 action refuses them; unchecked, the child ran with no stdin,
    /// stdout or stderr at all.
    func testPipesAboveOpenMaxReachTheChild() async throws {
        let high = try HighDescriptors()
        defer { high.release() }
        try high.occupyTheLowOnes()
        let process = try shell("read -r line; echo \"got $line\"; echo oops >&2; exit 3")
        high.release()
        process.sendLine("hello")
        var out = Data()
        for await chunk in process.output { out += chunk }
        let exit = await process.exitStatus
        XCTAssertEqual(String(bytes: out, encoding: .utf8), "got hello\n")
        XCTAssertEqual(exit, CodeCLIProcess.Exit(status: 3, signaled: false, stderr: "oops\n"))
    }

    /// A descriptor the child cannot get is a launch error, not a child without it.
    func testARefusedDescriptorIsALaunchError() {
        XCTAssertThrowsError(try SpawnFileActions(stdin: 0, stdout: -1, stderr: 2)) { error in
            guard case CodeCLIProcess.LaunchError.spawn(EBADF) = error else { return XCTFail("\(error)") }
        }
    }

    /// A line sent after `closeInput` never reaches the child; the ones
    /// before it do, then EOF.
    func testALineSentAfterCloseIsDropped() async throws {
        let process = try shell("cat")
        process.sendLine("one")
        process.closeInput()
        process.sendLine("two")
        var out = Data()
        for await chunk in process.output { out += chunk }
        let exit = await process.exitStatus
        XCTAssertEqual(String(bytes: out, encoding: .utf8), "one\n")
        XCTAssertTrue(exit.succeeded)
    }

    /// Writes from many threads racing the close (as `--serve` requests do
    /// with a terminate): every write runs before the close or not at all,
    /// and the close runs once.
    func testConcurrentWritesNeverFollowTheClose() async {
        final class Events: @unchecked Sendable {
            private let lock = NSLock()
            private var list: [String] = []
            func add(_ event: String) { lock.withLock { list.append(event) } }
            var all: [String] { lock.withLock { list } }
        }
        for round in 0 ..< 50 {
            let events = Events()
            let channel = CodeCLIInputChannel(
                write: { data in events.add(String(bytes: data, encoding: .utf8) ?? "?") },
                close: { events.add("close") }
            )
            DispatchQueue.concurrentPerform(iterations: 40) { i in
                if i == 20 { channel.close() }
                channel.write(Data("w\(i)".utf8))
                if i.isMultiple(of: 13) { channel.close() }
            }
            channel.waitUntilIdle()
            let all = events.all
            XCTAssertEqual(all.filter { $0 == "close" }.count, 1, "round \(round): one close")
            XCTAssertEqual(all.last, "close", "round \(round): a write after the close: \(all)")
        }
    }

    /// The `prepare` overload: a slow `prepare` still hands every batch over in order, the `flush` after the last
    /// chunk, and `onExit` only after the last `onBatch`.
    func testPreparedBatchesArriveInOrderBeforeTheExit() async throws {
        struct Numbered: Decodable, Sendable { let n: Int }
        let process = try shell("for n in 1 2 3 4 5 6; do echo \"{\\\"n\\\":$n}\"; sleep 0.02; done")
        addTeardownBlock {
            process.terminateGroup()
            _ = await process.exitStatus
        }
        var events: [String] = []
        let exited = expectation(description: "exit")
        process.streamDecodedLines(as: Numbered.self) { lines in
            try? await Task.sleep(for: .milliseconds(30))
            return lines.map(\.n)
        } flush: {
            [0]
        } onBatch: { numbers in
            events += numbers.map(String.init)
        } onExit: { exit, malformed in
            XCTAssertTrue(exit.succeeded)
            XCTAssertEqual(malformed, 0)
            events.append("exit")
            exited.fulfill()
        }
        await fulfillment(of: [exited], timeout: 10)
        XCTAssertEqual(events, ["1", "2", "3", "4", "5", "6", "0", "exit"])
    }

    /// A full index run through a real child, one line per file: the builder coalesces the chunks, every line
    /// reaches the index, and the last batch is the finished one.
    func testAFullRunStreamReachesTheIndexWhole() async throws {
        let script = "for n in $(seq 1 200); do echo \"{\\\"file\\\":\\\"f$n.go\\\",\\\"lang\\\":\\\"go\\\",\\\"symbols\\\":[]}\"; done; "
            + "echo '{\"done\":true,\"files\":200,\"symbols\":0,\"ms\":1}'"
        let process = try shell(script)
        addTeardownBlock {
            process.terminateGroup()
            _ = await process.exitStatus
        }
        let index = WorkbenchCodeIndex()
        let builder = index.makeFullRunBuilder()
        var batches: [(lines: Int, finished: Bool)] = []
        let exited = expectation(description: "exit")
        process.streamDecodedLines(as: CodeIndexLine.self) { lines in
            await builder.apply(lines)
        } flush: {
            await builder.flush()
        } onBatch: { batch in
            index.publish(batch)
            batches.append((batch.lineCount, batch.finished))
        } onExit: { _, malformed in
            XCTAssertEqual(malformed, 0)
            exited.fulfill()
        }
        await fulfillment(of: [exited], timeout: 10)
        XCTAssertEqual(batches.map(\.lines).reduce(0, +), 201, "every line applied once")
        XCTAssertEqual(batches.last?.finished, true)
        XCTAssertEqual(batches.filter(\.finished).count, 1)
        XCTAssertEqual(index.files.count, 200)
        XCTAssertEqual(index.files.first, "f1.go")
    }

    func testTerminateKillsTheWholeGroupAndReaps() async throws {
        let process = try shell("sleep 30 & echo $!; wait")
        // A failure before `terminateGroup` still kills and reaps the group;
        // after a pass this signals nobody (the process knows it was reaped).
        addTeardownBlock {
            process.terminateGroup()
            _ = await process.exitStatus
        }
        // The pid arrives as stdout's first line; a shell that dies first
        // ends the stream, so the unwrap fails instead of the test hanging.
        var printed = Data()
        for await chunk in process.output {
            printed += chunk
            if printed.contains(UInt8(ascii: "\n")) { break }
        }
        let line = String(bytes: printed, encoding: .utf8) ?? ""
        let child = try XCTUnwrap(pid_t(line.trimmingCharacters(in: .whitespacesAndNewlines)))
        XCTAssertEqual(getpgid(child), process.pid, "the child shares the CLI's own group")
        XCTAssertNotEqual(process.pid, getpgrp(), "never Watchtower's group")
        process.terminateGroup()
        let exit = await process.exitStatus
        XCTAssertTrue(exit.signaled)
        let childGone = await eventually { kill(child, 0) == -1 }
        XCTAssertTrue(childGone, "the grandchild went with the group")
        process.terminateGroup() // idempotent after the reap: signals nobody
    }

    func testRunsAtUtilityQoS() async throws {
        let process = try shell("ps -o pri= -p $$; exit 0")
        var out = Data()
        for await chunk in process.output { out += chunk }
        _ = await process.exitStatus
        let priority = try XCTUnwrap(Int(String(bytes: out, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""))
        XCTAssertLessThan(priority, 31, "utility QoS lowers the scheduling priority below the default 31")
    }

    func testAMissingExecutableIsNotFound() {
        XCTAssertThrowsError(try CodeCLIProcess.launch(executable: "/nonexistent/watchtower", arguments: [], environment: [:])) {
            XCTAssertEqual($0.localizedDescription, "The watchtower command-line tool was not found.")
        }
    }

    // MARK: CodeSearchRun

    func testCancelledSearchKillsTheChildAndCallsNothing() async throws {
        var matches: [CodeSearchMatch] = []
        var outcomes: [CodeSearchRun.Outcome] = []
        let run = CodeSearchRun.start(
            folder: stub.directory, options: CodeSearchOptions(query: "hit"),
            executable: stub.executable.path, environment: stub.environment()
        ) { matches.append($0) } onDone: { outcomes.append($0) }
        let matched = await eventually { matches.count == 1 }
        XCTAssertTrue(matched)
        XCTAssertEqual(matches.first?.path, "a.swift")
        run.cancel()
        await stub.assertAllGroupsReaped()
        try await Task.sleep(for: .milliseconds(100))
        XCTAssertEqual(outcomes, [])
    }

    func testSearchWithoutTheCLIFails() async {
        var outcomes: [CodeSearchRun.Outcome] = []
        let run = CodeSearchRun.start(
            folder: stub.directory, options: CodeSearchOptions(query: "x"), executable: nil, environment: [:]
        ) { _ in } onDone: { outcomes.append($0) }
        XCTAssertEqual(outcomes, [], "reported after start returns")
        let done = await eventually { !outcomes.isEmpty }
        XCTAssertTrue(done)
        XCTAssertEqual(outcomes, [.failed("The watchtower command-line tool was not found.")])
        withExtendedLifetime(run) {}
    }
}
