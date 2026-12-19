import DesignKit
import GRDB
import SwiftUI
import WatchtowerCore

/// Project setup's **Agent browser** switch (#3215, mockup state 4), a row of the
/// "Agent" settings.
struct ProjectSetupBrowserSection: View {
    let model: BrowserSwitchModel

    static let title = "Agent browser"
    static let caption = "Sessions in this workbench can open sites you allow, in a browser panel beside the session. "
        + "Takes effect at once: off closes this workbench's open browsers and the agent's commands answer "
        + "“the agent browser is off”."

    var body: some View {
        BrowserSwitchRow(model: model, title: Self.title, caption: Self.caption)
    }
}

/// Settings, Profile: **Agent browser in chats** (mockup state 11).
struct ChatBrowserSettingsSection: View {
    @State private var model: BrowserSwitchModel

    init(pool: DatabasePool, runner: CLIRunnerProtocol? = ProcessCLIRunner.makeDefault()) {
        _model = State(initialValue: BrowserSwitchModel(scope: .chats, pool: pool, runner: runner))
    }

    static let title = "Agent browser in chats"
    static let caption = "Chats can open sites you allow, in a Browser panel beside the chat. "
        + "A chat that works in a workbench follows that workbench's switch instead."

    var body: some View {
        Section {
            BrowserSwitchRow(model: model, title: Self.title, caption: Self.caption)
        }
    }
}

/// A switch over `BrowserSwitchModel`, with its failure under it.
struct BrowserSwitchRow: View {
    let model: BrowserSwitchModel
    let title: String
    let caption: String

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            SettingRow(title: title, caption: caption) {
                if let isOn = model.isOn {
                    Toggle(title, isOn: Binding(get: { isOn }, set: { on in Task { await model.set(on) } }))
                        .labelsHidden()
                        .disabled(model.isWriting)
                } else if model.error == nil {
                    ProgressView().controlSize(.small)
                }
            }
            if let error = model.error {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(Tone.error)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .task(id: ObjectIdentifier(model)) { await model.load() }
    }
}
