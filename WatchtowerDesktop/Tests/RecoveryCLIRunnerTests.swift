import Darwin
import Foundation
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import XCTest

/// `RecoveryCLIRunner` over a stub `watchtower` that records its argv, its
/// environment and its stdin, then prints a scripted answer. The stub uses
/// shell builtins only, so it starts no child of its own; a stub a hung
/// test left running is killed in teardown.
final class RecoveryCLIRunnerTests: XCTestCase {
    private static let phrase = "AUHV-H5QP-4E3D-6A3Q-SFMN-KP7N"
    private var dir: URL!

    override func setUpWithError() throws {
        try super.setUpWithError()
        dir = FileManager.default.temporaryDirectory.appendingPathComponent("recovery-cli-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        // The runner waits for the stub, so it has normally exited; one a
        // hung test left running is killed here. Only while its pid still
        // runs /bin/sh (the stub's interpreter): a pid reused since is left
        // alone.
        if let text = try? String(contentsOf: dir.appendingPathComponent("pid"), encoding: .utf8),
           let pid = pid_t(text.trimmingCharacters(in: .whitespacesAndNewlines)), pid > 1,
           Self.executable(of: pid) == "/bin/sh" {
            _ = kill(pid, SIGKILL)
        }
        try? FileManager.default.removeItem(at: dir)
        try super.tearDownWithError()
    }

    private static func executable(of pid: pid_t) -> String? {
        var buffer = [CChar](repeating: 0, count: Int(MAXPATHLEN) * 4)
        guard proc_pidpath(pid, &buffer, UInt32(buffer.count)) > 0 else { return nil }
        return String(cString: buffer)
    }

    /// A stub that answers `answer` on stdout and exits `code`; it reads one
    /// stdin line only when `readsStdin`.
    private func runner(answer: String, code: Int32 = 0, readsStdin: Bool = true) throws -> RecoveryCLIRunner {
        let stub = dir.appendingPathComponent("watchtower")
        let d = dir.path
        let read = readsStdin ? "IFS= read -r line; printf '%s' \"$line\" > '\(d)/stdin'" : ":"
        let script = """
        #!/bin/sh
        printf '%s' "$$" > '\(d)/pid'
        for a in "$@"; do printf '%s\\n' "$a"; done > '\(d)/argv'
        export -p > '\(d)/env'
        \(read)
        printf '%s\\n' 'progress line'
        while IFS= read -r l; do printf '%s\\n' "$l"; done < '\(d)/answer'
        printf '%s\\n' 'stub stderr' >&2
        exit \(code)
        """
        try (answer + "\n").write(to: dir.appendingPathComponent("answer"), atomically: true, encoding: .utf8)
        try script.write(to: stub, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: stub.path)
        return RecoveryCLIRunner(binaryPath: stub.path) { ["PATH": "/usr/bin:/bin", "HOME": d] }
    }

    private func recorded(_ name: String) throws -> String {
        try String(contentsOf: dir.appendingPathComponent(name), encoding: .utf8)
    }

    func testUnlockSendsThePhraseOnStdinOnly() async throws {
        let cli = try runner(answer: #"{"ok":true,"already_unlocked":false}"#)
        let answer = try await cli.unlock(phrase: Self.phrase)
        XCTAssertEqual(answer, RecoveryUnlockAnswer(ok: true, alreadyUnlocked: false))

        let argv = try recorded("argv").split(separator: "\n").map(String.init)
        XCTAssertEqual(argv, ["db", "key", "recovery", "unlock", "--phrase-stdin", "--json"])
        XCTAssertEqual(try recorded("stdin"), Self.phrase, "one stdin line, the newline ending it")
        let normalized = Self.phrase.replacingOccurrences(of: "-", with: "")
        for text in [try recorded("argv"), try recorded("env")] {
            XCTAssertFalse(text.contains(Self.phrase))
            XCTAssertFalse(text.contains(normalized))
            XCTAssertFalse(text.contains("AUHV"))
        }
    }

    func testFinalLineIsParsed() async throws {
        let created = #"{"ok":true,"phrase":"ABCD-EFGH-IJKL-MNOP-QRST-UVWX","created_at":"2026-12-12T10:00:00Z","replaced":true}"#
        let create = try await runner(answer: created).create()
        XCTAssertEqual(create.phrase, "ABCD-EFGH-IJKL-MNOP-QRST-UVWX")
        XCTAssertTrue(create.replaced)
        XCTAssertEqual(try recorded("argv").split(separator: "\n"), ["db", "key", "recovery", "create", "--json"])

        let forget = try await runner(answer: #"{"ok":true,"removed":true}"#).forget()
        XCTAssertTrue(forget.removed)
        XCTAssertEqual(try recorded("argv").split(separator: "\n"), ["db", "key", "recovery", "forget", "--json"])
    }

    /// Exit 1 with the error line: the answer, decoded. The CLI checks the
    /// recovery file before it reads the phrase, so it may exit without
    /// reading stdin; the write must not fail the call.
    func testNonZeroExitWithAnErrorLine() async throws {
        let line = #"{"ok":false,"error":"wrong_phrase","message":"That phrase doesn't open this recovery file. Check it and try again."}"#
        do {
            _ = try await runner(answer: line, code: 1).unlock(phrase: Self.phrase)
            XCTFail("expected the refusal")
        } catch RecoveryCLIError.answer(let answer) {
            XCTAssertEqual(answer.error, .wrongPhrase)
            XCTAssertEqual(answer.message, "That phrase doesn't open this recovery file. Check it and try again.")
        }

        let missing = #"{"ok":false,"error":"recovery_missing","message":"This folder has no recovery file."}"#
        do {
            _ = try await runner(answer: missing, code: 1, readsStdin: false).unlock(phrase: Self.phrase)
            XCTFail("expected the refusal")
        } catch RecoveryCLIError.answer(let answer) {
            XCTAssertEqual(answer.error, .recoveryMissing)
        }
    }

    func testNoResultLineIsALaunchFailure() async throws {
        do {
            _ = try await runner(answer: "not json", code: 2).unlock(phrase: Self.phrase)
            XCTFail("expected a failure")
        } catch RecoveryCLIError.launch(let message) {
            XCTAssertEqual(message, "Watchtower couldn't finish: stub stderr")
        }
    }

    func testMissingBinaryIsALaunchFailure() async {
        let cli = RecoveryCLIRunner(binaryPath: dir.appendingPathComponent("absent").path) { [:] }
        do {
            _ = try await cli.unlock(phrase: Self.phrase)
            XCTFail("expected a failure")
        } catch RecoveryCLIError.launch(let message) {
            XCTAssertTrue(message.hasPrefix("Watchtower couldn't run its watchtower command:"), message)
            XCTAssertFalse(message.contains("AUHV"))
        } catch {
            XCTFail("\(error)")
        }
    }
}
