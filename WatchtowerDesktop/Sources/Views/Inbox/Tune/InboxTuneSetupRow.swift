import ChatUI
import SwiftUI

/// What Tune's row says of the Inbox setup (spec 2026-12-30-inbox-setup-mac,
/// E, G).
enum InboxTuneSetupRowState: Equatable {
    case summary(String), notSetUp, unreadable, loading

    /// The model's screen is what its open pane shows, or what it rests on;
    /// only a setup that is not read yet speaks through it here. Damaged words
    /// do not hide the setup, which was read, and the pane offers Start Over.
    @MainActor
    static func of(_ model: InboxSetupViewModel) -> Self {
        switch model.screen {
        case .loading: return .loading
        case .unreadable: return .unreadable
        case .damaged, .words, .drafting, .check: break
        }
        // Rules in force are said to be, also after a skip that left them.
        guard model.state == "rules" || !model.savedRules.isEmpty else { return .notSetUp }
        return .summary(InboxSetupRules.summary(model.savedRules))
    }

    /// The row's words and its button; nil while the setup is read.
    fileprivate var shown: (text: String, button: String)? {
        switch self {
        case .summary(let counts): (counts, "Edit")
        case .notSetUp: ("Not set up yet", "Set Up")
        case .unreadable: ("Couldn't read the setup", "Try Again")
        case .loading: nil
        }
    }
}

/// "What matters to you" under Tune's title: how the Inbox is set up now, and
/// the way to change it (quiet start mockup, screen 10).
struct InboxTuneSetupRow: View {
    let model: InboxSetupViewModel
    /// Edit or Set Up.
    let onOpen: () -> Void

    static let title = "What matters to you"

    var body: some View {
        let state = InboxTuneSetupRowState.of(model)
        HStack(spacing: Spacing.medium) {
            // One under the other in a narrow pane.
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Spacing.medium) { words(state) }
                VStack(alignment: .leading, spacing: Spacing.tight) { words(state) }
            }
            Spacer(minLength: 0)
            if let button = state.shown?.button {
                Button(button) { press(state) }
                    .buttonStyle(.kitSecondary)
                    .fixedSize()
                    .accessibilityLabel("\(button), \(Self.title)")
            } else {
                ProgressView()
            }
        }
        .controlSize(.small)
        .padding(.horizontal, Spacing.medium)
        .padding(.bottom, Spacing.regular)
        .task(id: ObjectIdentifier(model)) { await model.load() }
        .accessibilityIdentifier("inbox.tune.setup")
    }

    @ViewBuilder
    private func words(_ state: InboxTuneSetupRowState) -> some View {
        Text(Self.title).fontWeight(.semibold)
        if let text = state.shown?.text {
            Text(text).foregroundStyle(.secondary)
        }
    }

    private func press(_ state: InboxTuneSetupRowState) {
        guard state == .unreadable else { return onOpen() }
        Task { await model.load() }
    }
}

/// The setup's own screens in the place of Tune's chat. ‹ goes one step back,
/// from the words to the rules and from the rules to the chat; ✕ leaves Tune.
/// Neither ends the AI's work (C102).
struct InboxTuneSetupPane: View {
    let model: InboxSetupViewModel
    /// To the chat.
    let onBack: () -> Void
    let onClose: () -> Void
    let onSaved: () -> Void

    var body: some View {
        VStack(spacing: 0) {
            KitPaneHeader {
                Button(action: back) { Image(systemName: "chevron.left") }
                    .buttonStyle(.kitIcon(isOn: false))
                    .help("Back")
                    .accessibilityLabel("Back")
                Text(InboxTuneSetupRow.title)
                    .font(.headline)
                    .lineLimit(1)
            } center: {
                EmptyView()
            } trailing: {
                Button(action: close) { Image(systemName: "xmark") }
                    .buttonStyle(.kitIcon(isOn: false))
                    .help(InboxTuningTexts.closeHelp)
                    .accessibilityLabel("Close")
            }
            .controlSize(.small)
            Divider()
            InboxSetupView(model: model, place: .tune, onSaved: onSaved)
        }
        .onExitCommand(perform: close)
    }

    private func back() {
        ComposedText.commit()
        if model.screen == .check {
            model.leaveCheck()
        } else if model.backFromWords() {
            return
        }
        onBack()
    }

    private func close() {
        ComposedText.commit()
        onClose()
    }
}
