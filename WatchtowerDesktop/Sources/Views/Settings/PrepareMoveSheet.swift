import DesignKit
import SwiftUI
import WatchtowerCore

/// Prepare to move to a new Mac (spec §5.8, §8.1), a sheet over Settings →
/// System. The state lives in `DatabaseRecoveryCenter`; this view only binds
/// it to `PrepareMoveSheetContent`.
struct PrepareMoveSheet: View {
    let center: DatabaseRecoveryCenter
    /// Copy reads "Copied" for two seconds.
    @State private var copies = 0
    @State private var showsCopied = false

    var body: some View {
        PrepareMoveSheetContent(
            state: center.state,
            showsCopied: showsCopied,
            createDisabled: center.isForgetting,
            saveFileError: center.saveFileError,
            onSaveFile: { center.saveRecoveryFile() },
            onCancel: { center.close() },
            onCreate: { center.create() },
            onCopy: {
                center.copyPhrase()
                copies += 1
            },
            onDone: { center.acknowledge() }
        )
        .interactiveDismissDisabled(!center.state.isDismissable)
        .task(id: copies) {
            guard copies > 0 else { return }
            showsCopied = true
            do {
                try await Task.sleep(for: .seconds(2))
            } catch {
                return // a newer copy restarted the label
            }
            showsCopied = false
        }
    }
}

/// The sheet's states (mockups §5): the intro with Cancel and Create (or
/// Replace) Recovery Phrase, a spinner while the CLI runs, the phrase in six
/// monospace groups with Copy and Done, and the CLI's sentence with Close.
/// The phrase is plain `Text`, which offers no selection and no text
/// services, so Copy (concealed, cleared) is its only way to the pasteboard.
struct PrepareMoveSheetContent: View {
    let state: PrepareMoveModel.State
    var showsCopied = false
    /// A forget runs: Create waits (the center refuses it anyway).
    var createDisabled = false
    /// Why Save Recovery File… did not go through.
    var saveFileError: String?
    var onSaveFile: () -> Void = {}
    let onCancel: () -> Void
    let onCreate: () -> Void
    let onCopy: () -> Void
    let onDone: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            Text(DatabaseKeyCopy.prepareTitle)
                .font(.headline)
            switch state {
            case .closed, .intro: intro
            case .working: working
            case .phrase(let text): phrase(text)
            case .error(let message): error(message)
            }
        }
        .padding(Spacing.page)
        .frame(width: PaneWidth.narrowPage, alignment: .leading)
    }

    @ViewBuilder
    private var intro: some View {
        Text(DatabaseKeyCopy.prepareIntro)
            .fixedSize(horizontal: false, vertical: true)
        Text(DatabaseKeyCopy.prepareWarning)
            .font(.callout)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
        if let line = state.replacesLine {
            Text(line)
                .font(.callout)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        HStack(spacing: Spacing.regular) {
            Spacer()
            Button(DatabaseKeyCopy.cancelButton, action: onCancel)
                .buttonStyle(.kitSecondary)
                .keyboardShortcut(.cancelAction)
            Button(state.createButton ?? DatabaseKeyCopy.createPhraseButton, action: onCreate)
                .buttonStyle(.kitPrimary)
                .keyboardShortcut(.defaultAction)
                .disabled(createDisabled)
        }
    }

    private var working: some View {
        HStack {
            Spacer()
            ProgressView().controlSize(.small)
            Spacer()
        }
    }

    /// The phrase as six groups of four joined by dashes (`PrepareMoveModel`
    /// groups it), as it is typed on the new Mac.
    @ViewBuilder
    private func phrase(_ text: String) -> some View {
        Text(text)
            .font(.title3.monospaced())
            .frame(maxWidth: .infinity)
            .padding(.vertical, Spacing.regular)
        Text(DatabaseKeyCopy.phraseNote)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
        Text(DatabaseKeyCopy.phraseFileNote)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
        if let saveFileError {
            Text(saveFileError)
                .foregroundStyle(Tone.status("red"))
                .fixedSize(horizontal: false, vertical: true)
        }
        HStack(spacing: Spacing.regular) {
            Button(DatabaseKeyCopy.saveRecoveryFileButton, action: onSaveFile)
                .buttonStyle(.kitSecondary)
            Spacer()
            Button(showsCopied ? DatabaseKeyCopy.copiedButton : DatabaseKeyCopy.copyButton, action: onCopy)
                .buttonStyle(.kitSecondary)
            Button(DatabaseKeyCopy.doneButton, action: onDone)
                .buttonStyle(.kitPrimary)
                .keyboardShortcut(.defaultAction)
        }
    }

    @ViewBuilder
    private func error(_ message: String) -> some View {
        Text(message)
            .foregroundStyle(Tone.status("red"))
            .fixedSize(horizontal: false, vertical: true)
        HStack {
            Spacer()
            Button(DatabaseKeyCopy.closeButton, action: onCancel)
                .buttonStyle(.kitPrimary)
                .keyboardShortcut(.defaultAction)
        }
    }
}
