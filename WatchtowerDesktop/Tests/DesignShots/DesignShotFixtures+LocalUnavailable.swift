import AppKit
import DesignKit
import SwiftUI
@testable import WatchtowerCore
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// Settings → On This Mac Only → When the local model is unavailable: one
/// frame per `unavailable` state of `docs/design/mockups/local-llm-setup`, and
/// of the states it lacks. Sample data only.
@MainActor
enum LocalUnavailableShotFixtures {
    private struct Sample {
        let name: String
        let state: String
        let text: String
        var choice = "cloud"
        var enabled = true
        var sources = #"["slack","email"]"#
        var allowed = true
        var cloudAllowed = true
        var capable = true
        var host = false
        var sentWeek = 0
        /// The next read fails.
        var isLost = false

        var json: String {
            """
            {"state":"\(state)","text":"\(text)","skipped_week":0,"models":["\(LocalModelSetupStage.muse)"],"enabled":\(enabled),
             "sources":\(sources),"model":"\(LocalModelSetupStage.muse)","server":"http://127.0.0.1:11434","on_battery":false,
             "allowed":\(allowed),"model_names":\(LocalModelSetupStage.names),"when_unavailable":"\(choice)",
             "cloud_allowed":\(cloudAllowed),"cloud_capable":\(capable),"host_waits":\(host),"cloud_from":"","sending":false,
             "sent_week":\(sentWeek)}
            """
        }
    }

    private static let down = "Local server isn't running"
    private static let since = " · work has been waiting since 14:20"

    private static let samples = [
        Sample(name: "wait", state: "server_down", text: down + since, choice: "wait"),
        Sample(name: "allowed", state: "ready", text: "Ready"),
        Sample(name: "first-30-minutes", state: "server_down", text: down + " · work goes to Claude or Codex from 14:50"),
        Sample(name: "sending", state: "server_down", text: down + " · work has been going to Claude or Codex since 14:50", sentWeek: 14),
        Sample(name: "back", state: "ready", text: "Ready", sentWeek: 14),
        Sample(name: "slow", state: "server_slow", text: "Local server is slow to answer" + since),
        Sample(name: "invalid", state: "server_invalid", text: "Local server gives no valid answer · work waits"),
        Sample(name: "battery", state: "on_battery", text: "Waiting for power" + since),
        Sample(name: "forbidden", state: "server_down", text: down + since, cloudAllowed: false),
        Sample(name: "other-provider", state: "server_down", text: down + since, capable: false),
        Sample(name: "host", state: "server_down", text: down + since, host: true),
        Sample(name: "three-sources", state: "ready", text: "Ready", sources: #"["slack","email","meetings"]"#),
        Sample(name: "off-sent", state: "off", text: "", enabled: false, sentWeek: 1),
        Sample(name: "policy-off", state: "managed", text: "Managed by your organization", enabled: false, allowed: false,
               cloudAllowed: false, sentWeek: 1),
        Sample(name: "status-lost", state: "ready", text: "Ready", isLost: true)
    ]

    static var shots: [DesignShot] {
        samples.map { sample in
            DesignShot(name: "local-unavailable-\(sample.name)", prepare: {
                AnyView(LocalOnlySettingsForm(model: await model(sample), setup: LocalModelSetupStage().setup)
                    .controlSize(.small).padding(Spacing.page).detailBackground())
            }, size: NSSize(width: 560, height: 0))
        } + [
            sheet("question", width: 470) {
                let model = await model(samples[0])
                await model.choose(.cloud)
                guard let question = model.sendingQuestion else { return AnyView(EmptyView()) }
                return AnyView(LocalSendingQuestionSheet(model: model, question: question))
            },
            sheet("sent") { await sent(items) },
            sheet("sent-many") { await sent(Array(repeating: items, count: 12).flatMap { $0 }) },
            sheet("sent-unreadable") { await sent(nil) }
        ]
    }

    private static func model(_ sample: Sample) async -> LocalOnlySettingsModel {
        let cli = LocalOnlyCLI()
        cli.answer("status", sample.json)
        let model = LocalOnlySettingsModel(makeRunner: { cli }, configPath: { "config.yaml" })
        await model.opened()
        if sample.isLost {
            cli.fail("status", stderr: "Error: config.yaml can't be read: permission denied")
            await model.refresh()
        }
        return model
    }

    private static let items = [
        #"{"at":"2026-12-24T15:10:00Z","tag":"ideas.digest_email","sources":["email"],"provider":"claude"}"#,
        #"{"at":"2026-12-24T14:52:00Z","tag":"briefing.daily","sources":["slack","email"],"provider":"claude"}"#,
        #"{"at":"2026-12-24T14:51:00Z","tag":"digest.channel","sources":["slack"],"provider":"codex"}"#,
        #"{"at":"2026-12-24T14:50:00Z","tag":"memory.extract_episodes_batch","sources":["slack","email","meetings"],"provider":"claude"}"#
    ]

    /// nil: the list can't be read.
    private static func sent(_ items: [String]?) async -> AnyView {
        let list = LocalSentList {
            guard let items else { throw CocoaError(.fileReadUnknown) }
            return Data("{\"items\":[\(items.joined(separator: ","))]}".utf8)
        }
        await list.load()
        return AnyView(LocalSentSheet(list: list) {})
    }

    private static func sheet(_ name: String, width: CGFloat = 520, _ make: @escaping @MainActor () async -> AnyView) -> DesignShot {
        DesignShot(name: "local-unavailable-\(name)", prepare: { AnyView(await make().background(Surface.window)) },
                   size: NSSize(width: width, height: 0))
    }
}
