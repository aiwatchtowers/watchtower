import Foundation
import XCTest
@testable import WatchtowerCore

/// Go's own `cmd/testdata` files, read in place, so a key renamed in
/// `ai local status`, `sent` or `models` breaks these tests instead of reading
/// as "work waits" or as no answer (cmd/ai_local_*_test.go write them).
@MainActor
final class LocalOnlyWireTests: XCTestCase {
    private func sample(_ name: String) throws -> Data {
        try Data(contentsOf: URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("cmd/testdata/\(name).golden.json"))
    }

    func testStatus() throws {
        let samples = try JSONDecoder().decode([String: LocalOnlyStatus].self, from: sample("ai_local_status"))
        var expected = LocalOnlyStatus(
            state: "model_missing", text: "Model isn't installed · since 14:50 work can go to Claude or Codex",
            skippedWeek: 1, models: ["other:latest"], enabled: true, sources: ["slack", "email"], model: "qwen",
            server: "http://127.0.0.1:11434", onBattery: true, allowed: true, waitingText: "", workError: "", fileBroken: false,
            download: PullLine(
                id: "0123456789abcdef", model: "muse-glimmer-1.5:30b", name: "Muse Glimmer 1.5", state: "failed",
                done: 8_000_000_000, total: 19_000_000_000, error: "no space left on device", errorKind: "other"
            ),
            modelNames: ["muse-glimmer-1.5:30b": "Muse Glimmer 1.5", "qwen4:35b-a3b-nvfp4": "Qwen 4 35B"],
            whenUnavailable: .cloud, cloudAllowed: true, cloudCapable: true, hostWaits: false, sentWeek: 2
        )
        let sending = try XCTUnwrap(samples["sending"])
        XCTAssertEqual(sending, expected)
        XCTAssertNotNil(sending.sendingLine)
        // A missing key decodes as nil, also one of a field added later.
        for (name, value) in Mirror(reflecting: sending).children {
            XCTAssertFalse(Mirror(reflecting: value).displayStyle == .optional && Mirror(reflecting: value).children.isEmpty,
                           "Go sends no \(name ?? "")")
        }

        expected.text = "Model isn't installed"
        expected.sentWeek = nil
        let unreadable = try XCTUnwrap(samples["sent_unreadable"])
        XCTAssertEqual(unreadable, expected)
        XCTAssertNil(unreadable.sentLine)
        XCTAssertNotNil(unreadable.sendingLine)
    }

    func testModels() throws {
        let list = try JSONDecoder().decode(LocalModelList.self, from: sample("ai_local_models"))
        XCTAssertTrue(list.isReady)
        XCTAssertEqual(list.serverText, "")
        XCTAssertEqual(list.version, "0.40.10")
        XCTAssertEqual(list.models.map(\.name), ["Muse Glimmer 1.5", "Qwen 4 35B"])
        XCTAssertEqual(list.models.map(\.minServer), ["0.40.25", "0.40.21"])
        XCTAssertEqual(list.models.map(\.needsNewerServer), [true, true])
        XCTAssertEqual(list.models.map(\.installed), [true, false])
    }

    func testSent() async throws {
        let data = try sample("ai_local_sent")
        let list = LocalSentList { data }
        await list.load()
        let day = ISO8601DateFormatter()
        XCTAssertEqual(list.items, [
            .init(at: try XCTUnwrap(day.date(from: "2030-03-10T10:10:00Z")), tag: "briefing.daily", sources: ["slack", "email"],
                  provider: "claude"),
            .init(at: try XCTUnwrap(day.date(from: "2030-03-08T10:20:00Z")), tag: "digest.channel", sources: ["slack"], provider: "codex")
        ])
        XCTAssertFalse(list.isUnreadable)
    }
}
