import Foundation
import XCTest
@testable import WatchtowerCore

/// Every `db start-fresh --json` line (`cmd/testdata/start_fresh_answers/`,
/// pinned by Go's `TestStartFresh_Goldens`) decodes into its
/// `DatabaseStartFreshResult`. The directory is read from disk, so a golden
/// with no expected result here fails.
final class StartFreshAnswerDecodingTests: XCTestCase {
    private static let goldensDir = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()   // Tests/Core
        .deletingLastPathComponent()   // Tests
        .deletingLastPathComponent()   // WatchtowerDesktop
        .deletingLastPathComponent()   // repo root
        .appendingPathComponent("cmd/testdata/start_fresh_answers")

    private static let stamp = "unreadable-20261212T100000Z"

    /// Each golden's file name, the CLI's exit code for it, and its result.
    private static let expected: [String: (exitCode: Int32, result: DatabaseStartFreshResult)] = [
        "set_aside.json": (0, .setAside([
            "agentlog.db.\(stamp)", "agentlog.db.\(stamp)-wal", "agentlog.db.\(stamp)-shm",
            "dbkey.json.\(stamp)", "dbkey.json.pending.\(stamp)", "dbkey.recovery.\(stamp)",
            "dbkey.dev.\(stamp)", "watchtower.db.\(stamp)-wal", "watchtower.db.\(stamp)-shm",
            "watchtower.db.\(stamp)"
        ])),
        "create_busy.json": refusal("create_busy",
                                    "Another Watchtower process is changing the database key. Try again in a moment."),
        "daemon_running.json": refusal("daemon_running",
                                       "Watchtower's background sync is running. Stop it (watchtower sync stop) and try again."),
        // Spec §6.5: Start fresh is refused in the swapped state.
        "encryption_unfinished.json": refusal("encryption_unfinished",
                                              "Encryption of this database did not finish and its unencrypted copy "
                                                  + "is still beside it. Run `watchtower db encrypt --restore-plaintext` "
                                                  + "to go back to it, or open the Watchtower app."),
        "failed.json": refusal("failed", "Watchtower couldn't set the database aside: no space left on device"),
        "key_file_exposed.json": refusal("key_file_exposed", DatabaseKeyCopy.keyFileExposedTitle),
        "keychain.json": refusal("keychain", "Watchtower couldn't read its database key. (OSStatus -26276)"),
        "locked.json": refusal("locked",
                               "Watchtower's database key is not available until you log in once after a restart."),
        "no_entitlement.json": refusal("no_entitlement",
                                       "This database is locked to the signed Watchtower app on this Mac. "
                                           + "Use the installed app, or point this build at its own workspace."),
        "no_key_source.json": refusal("no_key_source",
                                      "This Watchtower build can't open encrypted databases. "
                                          + "Use the installed app's watchtower command."),
        "not_needed.json": refusal("not_needed",
                                   "This database opens on this Mac. "
                                       + "Start fresh is only for a database this Mac can't unlock."),
        "refused_under_agent.json": refusal("refused_under_agent",
                                            "refusing to start fresh under an AI agent (CLAUDECODE is set): the owner "
                                                + "decides in Watchtower Desktop (or runs this from a plain Terminal)"),
        "sidecar_corrupt.json": refusal("sidecar_corrupt",
                                        "Watchtower couldn't read its database key. Its key file (dbkey.json) is damaged.")
    ]

    /// A refusal: the CLI exits 1 with its line.
    private static func refusal(_ code: String, _ message: String) -> (exitCode: Int32, result: DatabaseStartFreshResult) {
        (1, .failed(code: code, message: message))
    }

    func testEveryGoldenDecodesToItsCase() throws {
        let names = try FileManager.default.contentsOfDirectory(atPath: Self.goldensDir.path)
            .filter { $0.hasSuffix(".json") }
        XCTAssertFalse(names.isEmpty, "no goldens at \(Self.goldensDir.path)")
        XCTAssertEqual(Set(names), Set(Self.expected.keys), "a golden with no expected result, or one gone")
        for name in names.sorted() {
            guard let want = Self.expected[name] else { continue }
            let data = try Data(contentsOf: Self.goldensDir.appendingPathComponent(name))
            XCTAssertEqual(
                DatabaseStartFreshResult(stdout: data, exitCode: want.exitCode, stderr: "Error: …"), want.result, name
            )
        }
    }
}
