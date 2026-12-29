import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore
@testable import WatchtowerDesktop

/// The automation key launcher (spec 2026-12-08 §3.2, #2683 T6) as built,
/// against `docs/design/mockups/automation-start-form/index.html`: the
/// launcher with `d` typed and with no bindings, the card's Keys row and
/// the Settings leader row in each state, and the Stream Deck section below it
/// (`docs/design/mockups/stream-deck-answers/settings.png`). Sample data only
/// (`acme`).
@MainActor
enum KeyLauncherShotFixtures {
    static var shots: [DesignShot] {
        [
            DesignShot(name: "automation-key-launcher", size: NSSize(width: 600, height: 300)) {
                AnyView(launcher(typed: "d").padding(Spacing.page).detailBackground())
            },
            DesignShot(name: "automation-key-launcher-empty", size: NSSize(width: 600, height: 170)) {
                AnyView(launcher(typed: nil).padding(Spacing.page).detailBackground())
            },
            DesignShot(name: "automation-key-launcher-error", size: NSSize(width: 600, height: 170)) {
                AnyView(launcher(typed: nil, loadError: "Could not read automations: database is locked")
                    .padding(Spacing.page).detailBackground())
            },
            DesignShot(name: "automation-keys-row", size: NSSize(width: 620, height: 470)) {
                AnyView(keysRows().padding(Spacing.page).detailBackground())
            },
            DesignShot(name: "automation-leader-setting", size: NSSize(width: 620, height: 400)) {
                AnyView(leaderRows().detailBackground())
            },
            DesignShot(name: "stream-deck-setting", size: NSSize(width: 566, height: 470)) {
                AnyView(streamDeckRows().detailBackground())
            }
        ]
    }

    private static func row(
        _ id: Int64,
        _ name: String,
        group: QuickRunRow.Group = .workbench(id: 1, name: "acme"),
        state: QuickRunRow.State = .runnable,
        asksFirst: Bool = false,
        inputs: [StartFormField] = []
    ) -> QuickRunRow {
        QuickRunRow(id: id, name: name, group: group, kind: .button, asksFirst: asksFirst, state: state, lastRun: nil,
                    inputs: inputs)
    }

    /// The mockup's rows; `typed` nil = no bindings yet; `loadError`: the read failed.
    private static func launcher(typed: String?, loadError: String? = nil) -> some View {
        let rows = [
            row(1, "Release", asksFirst: true), row(2, "Deploy stage", asksFirst: true), row(3, "Deploy test"),
            row(4, "Weekly project report", group: .personal,
                inputs: [StartFormField(key: "project", label: "Project", type: .text)]),
            row(5, "Mail digest", group: .personal, state: .disabled)
        ]
        let sequences: [Int64: String] = typed == nil ? [:] : [1: "r", 2: "ds", 3: "dt", 4: "wr", 5: "m"]
        let model = KeyLauncherModel(rows: KeyLauncherRow.rows(rows, sequences: sequences), loadError: loadError)
        for key in typed ?? "" { _ = model.press(keyCode: PhysicalKey.keyCode(label: key) ?? 0) }
        return KeyLauncherView(model: model, onActivate: { _ in }, onOpenAutomations: {})
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
    }

    private static func keysRows() -> some View {
        let active = LeaderStatus.active(.defaultLeader)
        let states: [AutomationKeysRowState] = [
            .make(sequence: "wr", conflict: nil, recording: false, recorded: "", error: nil, leader: active),
            .make(sequence: nil, conflict: nil, recording: true, recorded: "dt", error: nil, leader: active),
            .make(sequence: nil, conflict: nil, recording: false, recorded: "d",
                  error: .prefix(short: "d", long: "dt", name: "Deploy test"), leader: active),
            .make(sequence: nil, conflict: nil, recording: false, recorded: "/", error: .notLetterOrDigit,
                  leader: active),
            .make(sequence: "wr", conflict: nil, recording: false, recorded: "", error: nil,
                  leader: .taken(.defaultLeader)),
            .make(sequence: "wr", conflict: nil, recording: false, recorded: "", error: nil, leader: .off)
        ]
        return VStack(alignment: .leading, spacing: Spacing.regular) {
            ForEach(Array(states.enumerated()), id: \.offset) { _, state in
                AutomationKeysRowContent(state: state, onRecord: {}, onClear: {})
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
    }

    /// As in Settings › General: a grouped form's "Automations" section, set, taken and off.
    private static func leaderRows() -> some View {
        let statuses: [LeaderStatus] = [.active(.defaultLeader), .taken(.defaultLeader), .off]
        return Form {
            ForEach(Array(statuses.enumerated()), id: \.offset) { _, status in
                Section("Automations") {
                    AutomationLeaderKeyContent(status: status, recording: false, error: nil,
                                               onRecord: {}, onTurnOff: {})
                }
            }
        }
        .formStyle(.grouped)
    }

    /// The Stream Deck section: on, a listener that did not start, and an old plugin with a refusal.
    private static func streamDeckRows() -> some View {
        let states: [(isOn: Bool, error: String?)] = [
            (true, nil),
            (true, "Could not start. Turn this off and on."),
            (true, "The Stream Deck plugin is old. Build and install it again.\n"
                + "Watchtower did not give the key to a program at Jan 5, 2026 at 9:41 AM: it is not the Stream Deck "
                + "plugin Watchtower knows. If the deck does not work, update Watchtower and the plugin.")
        ]
        return Form {
            ForEach(Array(states.enumerated()), id: \.offset) { _, state in
                Section("Stream Deck") {
                    StreamDeckContent(isOn: state.isOn, error: state.error) { _ in }
                }
            }
        }
        .formStyle(.grouped)
    }
}
