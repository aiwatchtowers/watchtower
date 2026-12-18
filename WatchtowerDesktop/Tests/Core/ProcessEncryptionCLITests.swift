import Foundation
import os
@testable import WatchtowerCore
import XCTest

/// `ProcessEncryptionCLI` over a real child: a `/bin/sh` stub stands in for
/// the `watchtower` binary (`ProcessCompactionCLITests`' pattern). Stubs that
/// run on write their pid into the `pidFile` FIFO once their traps are set
/// (read with a deadline, so a stub that dies first fails the test). A stub
/// that starts a background job runs it in its own process group
/// (`set -m`). tearDown, on every path a test can leave (a failed
/// assertion, a cancel, a timeout), kills the stub's child handle and waits
/// for it, SIGKILLs the stub's pid, kills each background job's whole
/// process group, and waits until every one of them is gone.
final class ProcessEncryptionCLITests: XCTestCase {
    private var directory: URL?
    private var child: (any CompactionChild)?
    private var startedPID: pid_t?

    override func tearDown() async throws {
        if let child {
            child.kill()
            _ = await child.waitForExit()
        }
        if let pid = startedPID {
            Darwin.kill(pid, SIGKILL)
            Self.waitUntilGone { Darwin.kill(pid, 0) }
        }
        // A background job's process group (`set -m` makes its pid the group
        // id) that the stub's trap did not end.
        if let text = try? String(contentsOfFile: sleepPIDFilePath, encoding: .utf8),
           let group = pid_t(text.trimmingCharacters(in: .whitespacesAndNewlines)) {
            killpg(group, SIGKILL)
            Self.waitUntilGone { killpg(group, 0) }
        }
        if let directory { try? FileManager.default.removeItem(at: directory) }
    }

    /// Waits, at most 5 s, until `probe` (a signal-0 send) says the target is
    /// gone. A zombie still answers until its parent reaps it; the bound
    /// keeps tearDown from hanging on one.
    private static func waitUntilGone(_ probe: () -> Int32) {
        for _ in 0..<500 where probe() == 0 {
            usleep(10_000)
        }
    }

    // MARK: - startEncrypt

    /// Every exit of spec §6.6 comes through as the status, with the result
    /// as the last stdout line and stderr captured.
    func testStartEncryptReadsEachExit() async throws {
        let lines: [Int32: String] = [
            0: #"{"encrypted":true,"files":["watchtower.db"],"key_id":"k"}"#,
            1: #"{"encrypted":false,"error":"boom"}"#,
            2: #"{"encrypted":false,"skipped":"disk"}"#,
            3: #"{"encrypted":false,"skipped":"daemon_running"}"#,
            4: #"{"encrypted":false,"skipped":"interrupted"}"#,
            5: #"{"encrypted":false,"skipped":"in_use"}"#,
            6: #"{"encrypted":false,"skipped":"busy"}"#,
            7: #"{"encrypted":false,"skipped":"unsupported_fs"}"#
        ]
        for (status, line) in lines.sorted(by: { $0.key < $1.key }) {
            let stub = try makeStub("""
            #!/bin/sh
            echo "schema format upgraded"
            echo "a line on stderr \(status)" >&2
            echo '\(line)'
            exit \(status)
            """)
            let child = try ProcessEncryptionCLI(executablePath: stub).startEncrypt {}
            self.child = child
            let exit = await child.waitForExit()
            XCTAssertEqual(exit.status, status)
            XCTAssertEqual(exit.reason, .exit)
            XCTAssertTrue(exit.stderr.contains("a line on stderr \(status)"), exit.stderr)
            let output = try decodeLastJSONLine(EncryptionRunOutput.self, from: exit.stdout)
            XCTAssertEqual(output, try JSONDecoder().decode(EncryptionRunOutput.self, from: Data(line.utf8)))
            self.child = nil
        }
    }

    /// The `{"phase":"encrypt"}` line reaches `onPhase` while the child still
    /// runs; another phase name does not.
    func testStartEncryptReportsThePhaseLineAsItArrives() async throws {
        let stub = try makeStub("""
        #!/bin/sh
        echo '{"phase":"other"}'
        echo '{"phase":"encrypt"}'
        read go < "\(goFilePath)"
        echo '{"encrypted":true,"files":["watchtower.db"],"key_id":"k"}'
        """)
        XCTAssertEqual(mkfifo(goFilePath, 0o600), 0)
        let count = OSAllocatedUnfairLock(initialState: 0)
        let (arrived, arrival) = AsyncStream<Void>.makeStream()
        let child = try ProcessEncryptionCLI(executablePath: stub).startEncrypt {
            count.withLock { $0 += 1 }
            arrival.yield()
        }
        self.child = child

        var arrivals = arrived.makeAsyncIterator()
        _ = await arrivals.next()
        XCTAssertEqual(count.withLock { $0 }, 1, "the line arrives while the stub waits")
        let go = goFilePath
        await Task.detached { FileHandle(forWritingAtPath: go)?.write(Data("go\n".utf8)) }.value

        let exit = await child.waitForExit()
        XCTAssertEqual(exit.status, 0)
        XCTAssertEqual(count.withLock { $0 }, 1)
    }

    /// SIGTERM (Skip, quit) reaches the child's handler: exit 4.
    func testTerminateEndsEncryptWithItsTrapStatus() async throws {
        let stub = try makeStub("""
        #!/bin/sh
        set -m
        interrupted() { kill $! 2>/dev/null; echo '{"encrypted":false,"skipped":"interrupted"}'; exit 4; }
        trap interrupted TERM
        sleep 3600 </dev/null >/dev/null 2>&1 &
        echo $! > "\(sleepPIDFilePath)"
        echo $$ > "\(pidFilePath)"
        wait $!
        """)
        let child = try ProcessEncryptionCLI(executablePath: stub).startEncrypt {}
        self.child = child
        try await waitForStubPID()

        child.terminate()
        let exit = await child.waitForExit()
        XCTAssertEqual(exit.status, 4)
        XCTAssertEqual(try decodeLastJSONLine(EncryptionRunOutput.self, from: exit.stdout).skipped, "interrupted")
    }

    // MARK: - check

    func testCheckDecodesLastLineAfterPreamble() async throws {
        let stub = try makeStub("""
        #!/bin/sh
        echo "schema format upgraded"
        echo '{"due":true,"reason":"leftover","files":["watchtower.db"],"db_bytes":0,"wal_bytes":0,'\
        '"free_disk_bytes":10,"needs_disk_bytes":0,"disk_ok":true,"skipped":"","failures":0,'\
        '"swapped":true,"restore_offered":true}'
        """)
        let check = try await ProcessEncryptionCLI(executablePath: stub).check()
        XCTAssertTrue(check.due)
        XCTAssertTrue(check.swapped)
        XCTAssertTrue(check.restoreOffered)
        XCTAssertEqual(check.dbBytes, 0)
    }

    /// A failing check prints a result line: its error is the detail, else
    /// stderr.
    func testCheckNonZeroExitThrowsWithItsError() async throws {
        let stub = try makeStub("""
        #!/bin/sh
        echo "database is locked" >&2
        echo '{"encrypted":false,"error":"the check could not read the database"}'
        exit 1
        """)
        do {
            _ = try await ProcessEncryptionCLI(executablePath: stub).check()
            XCTFail("exit 1 must throw")
        } catch let ProcessEncryptionCLI.Failure.exited(status, detail) {
            XCTAssertEqual(status, 1)
            XCTAssertEqual(detail, "the check could not read the database")
        }

        let bare = try makeStub("""
        #!/bin/sh
        echo "database is locked" >&2
        exit 1
        """)
        do {
            _ = try await ProcessEncryptionCLI(executablePath: bare).check()
            XCTFail("exit 1 must throw")
        } catch let ProcessEncryptionCLI.Failure.exited(_, detail) {
            XCTAssertTrue(detail.contains("database is locked"), detail)
        }
    }

    /// A quit during the check ends it with CancellationError, the child gone.
    func testCancellingCheckTerminatesChild() async throws {
        let stub = try makeStub("""
        #!/bin/sh
        echo $$ > "\(pidFilePath)"
        exec sleep 30
        """)
        let cli = ProcessEncryptionCLI(executablePath: stub)
        let check = Task { try await cli.check() }
        let pid = try await waitForStubPID()

        check.cancel()
        do {
            _ = try await check.value
            XCTFail("a cancelled check must throw")
        } catch is CancellationError {
            // expected
        }
        XCTAssertNotEqual(Darwin.kill(pid, 0), 0, "the check's child is gone")
    }

    // MARK: - restorePlaintext

    /// Success and each refusal come back as the answer line, whatever the
    /// exit; no line throws with stderr.
    func testRestoreReadsTheAnswerOnEveryExit() async throws {
        let answers: [(Int32, String, RestoreErrorCode?)] = [
            (0, #"{"restored":true,"files":["watchtower.db"],"set_aside":["watchtower.db.unreadable-1"]}"#, nil),
            (1, #"{"restored":false,"error":"copy_damaged","message":"damaged"}"#, .copyDamaged),
            (3, #"{"restored":false,"error":"daemon_running","message":"running"}"#, .daemonRunning),
            (5, #"{"restored":false,"error":"in_use","message":"open"}"#, .inUse),
            (6, #"{"restored":false,"error":"busy","message":"busy"}"#, .busy)
        ]
        for (status, line, code) in answers {
            let stub = try makeStub("""
            #!/bin/sh
            [ "$*" = "db encrypt --restore-plaintext --json" ] || exit 99
            echo '\(line)'
            exit \(status)
            """)
            let answer = try await ProcessEncryptionCLI(executablePath: stub).restorePlaintext()
            XCTAssertEqual(answer.restored, status == 0, line)
            XCTAssertEqual(answer.error, code, line)
        }

        let silent = try makeStub("""
        #!/bin/sh
        echo "panic: boom" >&2
        exit 2
        """)
        do {
            _ = try await ProcessEncryptionCLI(executablePath: silent).restorePlaintext()
            XCTFail("no answer line must throw")
        } catch let ProcessEncryptionCLI.Failure.exited(status, detail) {
            XCTAssertEqual(status, 2)
            XCTAssertTrue(detail.contains("panic: boom"), detail)
        }
    }

    /// A quit cancels the restore: SIGTERM, and a child that ignores it is
    /// SIGKILLed after the grace; the call returns once the child is gone
    /// and throws the cancellation (the next launch resumes from the marker).
    func testCancelledRestoreTerminatesThenKillsItsChild() async throws {
        let stub = try makeStub("""
        #!/bin/sh
        trap '' TERM
        echo $$ > "\(pidFilePath)"
        exec sleep 3600
        """)
        let cli = ProcessEncryptionCLI(executablePath: stub, restoreKillGrace: .milliseconds(200))
        let restore = Task { try await cli.restorePlaintext() }
        let pid = try await waitForStubPID()

        restore.cancel()
        do {
            _ = try await restore.value
            XCTFail("a cancelled restore must throw")
        } catch is CancellationError {
            // expected
        }
        XCTAssertNotEqual(Darwin.kill(pid, 0), 0, "the restore's child is gone")
    }

    func testMissingCLIThrows() async {
        do {
            _ = try await ProcessEncryptionCLI(executablePath: "/nonexistent/watchtower").restorePlaintext()
            XCTFail("a missing binary must throw")
        } catch {
            // `Process.run` fails: a launch failure, never a fake answer.
        }
    }

    // MARK: - Helpers

    private var pidFilePath: String {
        directory?.appendingPathComponent("stub.pid").path ?? "/dev/null"
    }

    private var sleepPIDFilePath: String {
        directory?.appendingPathComponent("sleep.pid").path ?? "/dev/null"
    }

    private var goFilePath: String {
        directory?.appendingPathComponent("go").path ?? "/dev/null"
    }

    /// Reads the stub's pid out of the `pidFilePath` FIFO. The read blocks
    /// until the stub writes it; if it has not within 30 s (the stub died
    /// first), a writer opened here ends the read with nothing and the test
    /// fails instead of hanging.
    @discardableResult
    private func waitForStubPID() async throws -> pid_t {
        let path = pidFilePath
        let reader = Task.detached { FileHandle(forReadingAtPath: path)?.readDataToEndOfFile() }
        let deadline = Task.detached {
            try await Task.sleep(for: .seconds(30))
            // The reader waits in open(2) for a writer: give it one, retrying
            // while the reader has not reached open yet (ENXIO).
            for _ in 0..<1_000 {
                let fd = open(path, O_WRONLY | O_NONBLOCK)
                if fd >= 0 {
                    close(fd)
                    return
                }
                try await Task.sleep(for: .milliseconds(10))
            }
        }
        let data = await reader.value
        deadline.cancel()
        let text = String(bytes: data ?? Data(), encoding: .utf8) ?? ""
        let pid = try XCTUnwrap(pid_t(text.trimmingCharacters(in: .whitespacesAndNewlines)), "the stub's pid within 30 s")
        startedPID = pid
        return pid
    }

    /// One directory per test; a later stub in the same test replaces the
    /// script.
    private func makeStub(_ script: @autoclosure () -> String) throws -> String {
        let directory = try self.directory ?? {
            let made = FileManager.default.temporaryDirectory
                .appendingPathComponent("ProcessEncryptionCLITests-\(UUID().uuidString)")
            try FileManager.default.createDirectory(at: made, withIntermediateDirectories: true)
            return made
        }()
        self.directory = directory
        let stub = directory.appendingPathComponent("watchtower")
        let text = script()
        try? FileManager.default.removeItem(at: stub)
        try text.write(to: stub, atomically: true, encoding: .utf8)
        if text.contains("> \"\(pidFilePath)\"") { XCTAssertEqual(mkfifo(pidFilePath, 0o600), 0) }
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: stub.path)
        return stub.path
    }
}
