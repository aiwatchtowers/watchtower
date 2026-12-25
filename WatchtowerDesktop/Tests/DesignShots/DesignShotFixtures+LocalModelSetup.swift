import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// Settings' local model setup: every screen of the window and every state of
/// the Local model row, one frame per state of
/// `docs/design/mockups/local-llm-setup` and of the states it lacks. Sample
/// data only.
@MainActor
enum LocalModelSetupShotFixtures {
    private typealias State = LocalModelSetupStage.State

    static var shots: [DesignShot] {
        // No Mac shows oneFits today: both listed models need the same memory.
        State.allCases.filter { $0 != .oneFits }.map(sheet) + [
            row("no-model", models: "[]", text: "Set up a local model to turn this on"),
            row("none-chosen", models: #"["muse-glimmer-1.5:30b"]"#, text: "Choose a local model to turn this on"),
            row("chosen", models: #"["muse-glimmer-1.5:30b"]"#, model: "muse-glimmer-1.5:30b", text: ""),
            row("long-name", models: "[]", model: "registry.example.com/acme/a-model-with-a-very-long-name:30b-instruct-q4", text: ""),
            row("forbidden", models: "[]", text: "Managed by your organization", allowed: false)
        ] + ([.downloading, .stopped, .failed, .testing, .testFailed, .saveFailed, .cancelFailed] as [State]).map {
            row($0.rawValue, models: "[]", text: "Set up a local model to turn this on", state: $0)
        }
    }

    private static func sheet(_ state: State) -> DesignShot {
        DesignShot(name: "local-model-setup-\(state)", prepare: {
            let stage = LocalModelSetupStage()
            await stage.reach(state)
            return AnyView(LocalModelSetupSheet(setup: stage.setup).background(Surface.window))
        }, size: NSSize(width: 470, height: 0))
    }

    /// The section with the window closed.
    private static func row(
        _ name: String, models: String, model: String = "", text: String, allowed: Bool = true, state: State? = nil
    ) -> DesignShot {
        DesignShot(name: "local-model-row-\(name)", prepare: {
            let stage = LocalModelSetupStage()
            if let state {
                await stage.reach(state)
                stage.setup.sheetClosed()
            }
            let cli = LocalOnlyCLI()
            cli.answer("status", """
            {"state":"off","text":"\(text)","skipped_week":0,"models":\(models),"enabled":false,"sources":[],"model":"\(model)",
             "server":"http://127.0.0.1:11434","on_battery":false,"allowed":\(allowed),"model_names":\(LocalModelSetupStage.names)}
            """)
            let settings = LocalOnlySettingsModel(makeRunner: { cli }, configPath: { "config.yaml" })
            await settings.opened()
            return AnyView(LocalOnlySettingsForm(model: settings, setup: stage.setup)
                .controlSize(.small).padding(Spacing.page).detailBackground())
        }, size: NSSize(width: 560, height: 0))
    }
}
