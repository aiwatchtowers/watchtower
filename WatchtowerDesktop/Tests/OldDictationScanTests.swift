import XCTest

/// macOS dictation is the only dictation in the Mac app (#3483): no source brings the app's own one
/// back, and the microphone permission is asked for meetings alone.
final class OldDictationScanTests: XCTestCase {
    private let desktop = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerDesktop

    func testTheMicrophoneTextNamesOnlyMeetings() throws {
        let script = desktop.deletingLastPathComponent().appendingPathComponent("scripts/build-app.sh")
        let text = try String(contentsOf: script, encoding: .utf8)
        let afterKey = try XCTUnwrap(text.components(separatedBy: "<key>NSMicrophoneUsageDescription</key>").dropFirst().first,
                                     "the app declares why it uses the microphone")
        let usage = try XCTUnwrap(afterKey.components(separatedBy: "</string>").first)
        XCTAssertTrue(usage.contains("meetings"), "the text was read: \(usage)")
        XCTAssertFalse(usage.localizedCaseInsensitiveContains("dictation"), usage)
    }

    func testNoSourceNamesTheOldDictation() throws {
        let names = ["DictationCenter", "DictationButton", "DictationCleanService", "dictationCenter"]
        // As prose, and as the argv the CLI took.
        let command = ["dictate" + " clean", #""dictate", "# + #""clean""#]
        let sources = desktop.appendingPathComponent("Sources")
        let enumerator = FileManager.default.enumerator(at: sources, includingPropertiesForKeys: nil)
        var scanned = 0
        var hits: [String] = []
        while let url = enumerator?.nextObject() as? URL {
            guard url.pathExtension == "swift" else { continue }
            scanned += 1
            let text = try Data(contentsOf: url) // bytes: a String search over the whole tree takes 20 s
            // The list of AI commands is one half of a pair with Go's; both halves drop the command together (Task 8).
            let banned = url.lastPathComponent == "ModelCommands.swift" ? names : names + command
            hits += banned.compactMap { name in
                text.range(of: Data(name.utf8)).map { _ in "\(url.lastPathComponent): \(name)" }
            }
        }
        XCTAssertGreaterThan(scanned, 500, "the scan found the sources")
        XCTAssertEqual(hits.sorted(), [])
    }
}
