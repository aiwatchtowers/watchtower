import Foundation
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The setup of a local model as the app wires it: what a save makes the rest
/// of the app read again.
@MainActor
final class AppStateLocalModelSetupTests: XCTestCase {
    private var folder: URL!

    override func setUp() async throws {
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("model-setup-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
    }

    override func tearDown() async throws {
        try? FileManager.default.removeItem(at: folder)
    }

    private func status(model: String) -> String {
        """
        {"state":"off","text":"","skipped_week":0,"models":["m:1"],"enabled":false,"sources":[],"model":"\(model)",
         "server":"","on_battery":false,"allowed":true,"file_broken":false,"download":null}
        """
    }

    func testASaveIsReadAgainEverywhere() async throws {
        let file = folder.appendingPathComponent("config.yaml").path
        try LocalOnlyConfigFile.write("ai:\n  ollama_url: http://localhost:1\n  local_only:\n    enabled: false\n    sources: []\n", to: file)
        let state = AppState.isolated()
        state.sharedConfig = ConfigService(configPath: file)
        let settingsCLI = LocalOnlyCLI()
        settingsCLI.answer("status", status(model: "m:1"))
        state.localOnlySettings = state.makeLocalOnlySettings { settingsCLI }

        let cli = LocalOnlyCLI()
        cli.answer("status", status(model: ""))
        cli.answer("models", """
        {"models":[{"name":"M","tag":"m:1","line":"","download_gb":19,"min_memory_gb":64,"min_server":"0.40.25","needs_free_gb":29,
         "installed":true,"fits_memory":true,"fits_disk":true,"needs_newer_server":false,"recommended":true}],
         "server_state":"ready","server_text":"","other_program":false,"version":"0.41.0","server":"http://localhost:1","memory_gb":64,
         "free_gb":100,"allowed":true}
        """)
        cli.answer("test", #"{"ok":true,"text":"Ready","context_tokens":32768,"reason":""}"#)
        cli.answer("set", #"{"saved":true,"needs_confirmation":false,"waiting":0}"#)
        let setup = state.makeLocalModelSetup { cli }
        setup.open()
        await setup.work?.value
        XCTAssertEqual(setup.step, .choose)

        // The CLI writes the file; nothing here has read it yet.
        try LocalOnlyConfigFile.write("ai:\n  ollama_url: http://localhost:2\n" + LocalOnlyConfigFile.on("email").dropFirst(4), to: file)
        XCTAssertEqual(state.sharedConfig.aiOllamaURL, "http://localhost:1")
        XCTAssertEqual(state.localOnly, .off)
        await LocalOnlySettings.$testConfigPath.withValue(file) {
            setup.startDownload()
            await setup.work?.value
        }
        XCTAssertEqual(setup.step, .ready)
        XCTAssertEqual(cli.sets, [["--model=m:1"]])
        XCTAssertTrue(cli.calls.allSatisfy { $0[1] == file }, "the file that Settings shows")
        XCTAssertEqual(state.sharedConfig.aiOllamaURL, "http://localhost:2")
        XCTAssertNotEqual(state.localOnly, .off)
        XCTAssertEqual(state.localOnly, .current(configPath: file))

        let deadline = ContinuousClock.now + .seconds(10)
        while state.localOnlySettings.status == nil, ContinuousClock.now < deadline {
            try await Task.sleep(for: .milliseconds(10))
        }
        XCTAssertEqual(state.localOnlySettings.status?.model, "m:1", "the section in Settings shows the saved model")
    }
}
