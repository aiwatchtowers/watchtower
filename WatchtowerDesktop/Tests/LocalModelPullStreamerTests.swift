import Darwin
import Foundation
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// `ai local pull` as a real child: a stub that names its process group in a
/// file, prints a line for each one the test writes into a FIFO, and has a
/// child of its own.
@MainActor
final class LocalModelPullStreamerTests: XCTestCase {
    private var directory: URL!

    override func setUp() async throws {
        directory = FileManager.default.temporaryDirectory.appendingPathComponent("pull-stub-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
    }

    override func tearDown() async throws {
        for pid in groups where killpg(pid, 0) == 0 { killpg(pid, SIGKILL) }
        try? FileManager.default.removeItem(at: directory)
    }

    private func path(_ name: String) -> String { directory.appendingPathComponent(name).path }

    private var groups: [pid_t] {
        ((try? String(contentsOfFile: path("pids"), encoding: .utf8)) ?? "").split(separator: "\n").compactMap { pid_t($0) }
    }

    private func streamer(_ body: String) throws -> LocalModelPullStreamer {
        let script = "#!/bin/sh\necho \"$*\" > '\(path("args"))'\necho $$ >> '\(path("pids"))'\n\(body)\n"
        let stub = path("watchtower")
        XCTAssertTrue(FileManager.default.createFile(atPath: stub, contents: Data(script.utf8), attributes: [.posixPermissions: 0o700]))
        return LocalModelPullStreamer(binaryPath: { stub }, configPath: { "/c.yaml" })
    }

    private func line(_ state: String, _ done: Int) -> String {
        #"{"id":"0123456789abcdef","model":"m","state":"\#(state)","done":\#(done),"total":9,"error":"","error_kind":""}"#
    }

    private func assertGroupEnds(file: StaticString = #filePath, line: UInt = #line) async {
        await bounded { !groups.isEmpty }
        let started = groups
        XCTAssertFalse(started.isEmpty, "the stub did not start", file: file, line: line)
        await bounded { !started.contains { killpg($0, 0) == 0 } }
        XCTAssertFalse(started.contains { killpg($0, 0) == 0 }, "the process group still runs", file: file, line: line)
    }

    /// Up to 10 seconds: a process tells nobody here when it begins or ends.
    private func bounded(_ condition: () -> Bool) async {
        let deadline = ContinuousClock.now + .seconds(10)
        while !condition(), ContinuousClock.now < deadline { try? await Task.sleep(for: .milliseconds(20)) }
    }

    func testLinesArriveOneByOne() async throws {
        XCTAssertEqual(mkfifo(path("go"), 0o600), 0)
        let gate = Darwin.open(path("go"), O_RDWR | O_CLOEXEC)
        defer { close(gate) }
        let puller = try streamer("""
        exec 3< '\(path("go"))'
        echo '\(line("running", 1))'
        read -r _ <&3
        echo 'not json'
        echo '\(line("done", 9))'
        """)
        var lines: [PullLine] = []
        for try await line in puller.start(model: "m:1") {
            lines.append(line)
            // The child goes on only after its first line was read here.
            if line.state == "running" { XCTAssertEqual(write(gate, "\n", 1), 1) }
        }
        XCTAssertEqual(lines.map(\.state), ["running", "done"])
        XCTAssertEqual(lines.map(\.done), [1, 9])
        let args = try String(contentsOfFile: path("args"), encoding: .utf8)
        XCTAssertEqual(args, "--config /c.yaml ai local pull m:1 --json\n")
        await assertGroupEnds()
    }

    func testARefusalKeepsItsText() async throws {
        for (body, text) in [
            ("echo 'a note' >&2; echo 'Error: Qwen 4 35B is already downloading' >&2; exit 1", "Qwen 4 35B is already downloading"),
            ("exit 1", "")
        ] {
            let puller = try streamer(body)
            let ended = await end(of: puller.start(model: "m")) { XCTFail("no line was printed") }
            XCTAssertEqual(ended, LocalModelPullEnded(text: text))
        }
    }

    /// Reads to the end; `onLine` runs for each line.
    private func end(of stream: AsyncThrowingStream<PullLine, Error>, onLine: () -> Void) async -> LocalModelPullEnded? {
        do {
            for try await _ in stream { onLine() }
            return nil
        } catch {
            return error as? LocalModelPullEnded
        }
    }

    func testAMissingBinaryIsAnError() async {
        let puller = LocalModelPullStreamer(binaryPath: { nil }, configPath: { "/c.yaml" })
        do {
            for try await _ in puller.start(model: "m") {}
            XCTFail("no error")
        } catch {
            guard case CLIRunnerError.binaryNotFound = error else { return XCTFail("\(error)") }
        }
    }

    /// A silent child with a child of its own.
    private var silent: String { "echo '\(line("running", 1))'\nsleep 300 &\nsleep 300" }

    func testStopEndsTheWholeGroup() async throws {
        let puller = try streamer(silent)
        let ended = await end(of: puller.start(model: "m")) { puller.stop() }
        XCTAssertEqual(ended, LocalModelPullEnded(text: ""), "stopped, with nothing to say")
        await assertGroupEnds()
    }

    func testDeinitEndsTheWholeGroup() async throws {
        var puller: LocalModelPullStreamer? = try streamer(silent)
        let stream = try XCTUnwrap(puller).start(model: "m")
        let ended = await end(of: stream) { puller = nil }
        XCTAssertEqual(ended, LocalModelPullEnded(text: ""))
        await assertGroupEnds()
    }

    func testAStopBeforeTheStartIsKept() async throws {
        let puller = try streamer(silent)
        let stream = puller.start(model: "m")
        puller.stop()
        _ = await end(of: stream) {}
        // It may have been stopped before the stub named itself.
        await bounded { !groups.contains { killpg($0, 0) == 0 } }
        for pid in groups { XCTAssertNotEqual(killpg(pid, 0), 0) }
    }
}
