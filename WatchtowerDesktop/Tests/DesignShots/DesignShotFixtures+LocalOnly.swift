import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// Settings → System → AI → On This Mac Only: the real section over a canned
/// `ai local status`, one frame per state of
/// `docs/design/mockups/local-only-raw-data`. The status texts are the CLI's
/// (`TestAILocalStatus_EveryState` in Go pins them). Sample data only.
@MainActor
enum LocalOnlyShotFixtures {
    private struct Sample {
        let name: String
        let state: String
        let text: String
        var enabled = true
        var sources = #"["slack","email"]"#
        var skipped = 0
        var allowed = true
        var models = #"["local-model:30b"]"#
        var model: String?
        var waitingText = ""
        var workError = ""
        var server = "http://127.0.0.1:11434"
        var fileBroken = false

        var json: String {
            """
            {"state":"\(state)","text":"\(text)","skipped_week":\(skipped),"models":\(models),"enabled":\(enabled),
             "sources":\(enabled ? sources : "[]"),"model":"\(model ?? (enabled ? "local-model:30b" : ""))","server":"\(server)",
             "on_battery":false,"allowed":\(allowed),"waiting_text":"\(waitingText)","work_error":"\(workError)","file_broken":\(fileBroken),
             "when_unavailable":"wait","cloud_allowed":\(allowed),"cloud_capable":true,"host_waits":false,"sent_week":0}
            """
        }
    }

    private static let since = " · work has been waiting since 14:20"

    private static let samples = [
        Sample(name: "off", state: "off", text: "", enabled: false),
        Sample(name: "ready", state: "ready", text: "Ready"),
        Sample(name: "ready-waiting", state: "ready", text: "Ready",
               waitingText: "work has been waiting since 14:20", workError: "database is locked"),
        Sample(name: "off-broken-file", state: "off",
               text: "Watchtower's settings can't be read. Open config.yaml and correct it.", enabled: false, models: "[]",
               server: "", fileBroken: true),
        Sample(name: "off-no-models", state: "off", text: "Local server isn't running", enabled: false, models: "[]"),
        Sample(name: "server-down-day", state: "server_down",
               text: "Local server isn't running · work has been waiting since Dec 22, 14:20"),
        Sample(name: "settings-lost", state: "settings_unread",
               text: "Watchtower's settings can't be read. Choose a model to repair them, or turn the switch off. All sources stay on this Mac.",
               sources: #"["slack","email","meetings"]"#, model: ""),
        Sample(name: "no-source", state: "no_source", text: "Choose at least one source: nothing is protected yet", sources: "[]"),
        Sample(name: "skipped", state: "ready", text: "Ready", skipped: 3),
        Sample(name: "server-down", state: "server_down", text: "Local server isn't running" + since),
        Sample(name: "model-missing", state: "model_missing", text: "Model isn't installed" + since),
        Sample(name: "not-this-mac", state: "not_this_mac", text: "Server or model isn't on this Mac" + since),
        Sample(name: "context", state: "context_too_small", text: "Local model's context is too small" + since),
        Sample(name: "lock-file", state: "lock_file", text: "Watchtower can't open the local model's lock file" + since),
        Sample(name: "battery", state: "on_battery", text: "Waiting for power" + since),
        Sample(name: "policy-on", state: "policy", text: "Local AI is turned off by your organization" + since, allowed: false),
        Sample(name: "policy-off", state: "managed", text: "Managed by your organization", enabled: false, allowed: false),
        Sample(name: "settings-unread", state: "settings_unread",
               text: "Watchtower's settings can't be read. Change any setting below the switch to repair them. All sources stay on this Mac."),
        Sample(name: "server-slow", state: "server_slow", text: "Local server is slow to answer")
    ]

    static var shots: [DesignShot] {
        samples.map { sample in
            shot(sample.name) { await model(ShotLocalCLI(status: sample.json)) }
        } + [
            shot("refused") {
                let model = await model(ShotLocalCLI(status: samples[1].json))
                await model.change(.server("http://192.0.2.1:11434"))
                return model
            },
            shot("test-failed") {
                let model = await model(ShotLocalCLI(status: samples[1].json))
                await model.test()
                return model
            },
            shot("unreadable") { await model(ShotLocalCLI(status: nil)) }
        ]
    }

    private static func shot(_ name: String, _ make: @escaping @MainActor () async -> LocalOnlySettingsModel) -> DesignShot {
        DesignShot(name: "local-only-\(name)", prepare: {
            let model = await make()
            return AnyView(LocalOnlySettingsForm(model: model, setup: LocalModelSetupStage().setup)
                .controlSize(.small).padding(Spacing.page).detailBackground())
        }, size: NSSize(width: 560, height: 0))
    }

    private static func model(_ cli: ShotLocalCLI) async -> LocalOnlySettingsModel {
        let model = LocalOnlySettingsModel(makeRunner: { cli }, configPath: { "config.yaml" })
        await model.opened()
        return model
    }
}

/// `ai local status` answers `status` (nil: it fails), `set` refuses, `test`
/// ends at its limit.
private struct ShotLocalCLI: CLIRunnerProtocol {
    let status: String?

    func run(args: [String]) async throws -> Data {
        if args.contains("set") {
            let refusal = "Error: The server http://192.0.2.1:11434 isn't on this Mac, so it can't be used while data must stay here"
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: refusal)
        }
        if args.contains("test") { return Data(#"{"ok":false,"text":"The test took too long and was stopped"}"#.utf8) }
        guard let status else { throw CLIRunnerError.nonZeroExit(code: 1, stderr: "") }
        return Data(status.utf8)
    }
}
