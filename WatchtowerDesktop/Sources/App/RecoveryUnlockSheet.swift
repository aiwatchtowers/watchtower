import DesignKit
import SwiftUI
import WatchtowerCore

/// Enter recovery phrase, a sheet over the key screen (spec §5.8, §8.1). The
/// model lives in AppState (`DatabaseKeyRecovery.unlock`); this view only
/// binds it to `RecoveryUnlockSheetContent`.
struct RecoveryUnlockSheet: View {
    let model: RecoveryUnlockModel

    var body: some View {
        RecoveryUnlockSheetContent(
            phase: model.phase,
            text: Binding(get: { model.text }, set: { model.edit($0) }),
            errorLine: model.errorLine,
            canUnlock: model.canUnlock,
            onCancel: { model.cancel() },
            onUnlock: { Task { await model.unlock() } },
            onContinue: { model.continueAfterUnlock() }
        )
        .interactiveDismissDisabled(model.phase == .working)
    }
}

/// The sheet's states: entry (the field, Cancel and Unlock), working (a
/// spinner and "Unlocking…", the field disabled, no buttons), a refusal under
/// the field, and Done with Continue.
///
/// The field shows the phrase grouped as it is typed (§8.1), so it is a
/// monospace text field rather than a dotted secure one. Nothing here puts
/// the phrase anywhere but the model: no pasteboard, no log, no defaults.
struct RecoveryUnlockSheetContent: View {
    let phase: RecoveryUnlockModel.Phase
    let text: Binding<String>
    let errorLine: String?
    let canUnlock: Bool
    let onCancel: () -> Void
    let onUnlock: () -> Void
    let onContinue: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            switch phase {
            case .entry, .working: entry
            case .done: done
            }
        }
        .padding(Spacing.page)
        .frame(width: PaneWidth.narrowPage, alignment: .leading)
    }

    private var isWorking: Bool { phase == .working }

    @ViewBuilder
    private var entry: some View {
        Text(DatabaseKeyCopy.recoverySheetTitle)
            .font(.headline)
        TextField("", text: text)
            .textFieldStyle(.kit)
            .font(.body.monospaced())
            .autocorrectionDisabled()
            .disabled(isWorking)
            .accessibilityLabel(DatabaseKeyCopy.recoverySheetTitle)
            .onSubmit { if canUnlock { onUnlock() } }
        if let errorLine {
            Text(errorLine)
                .font(.callout)
                .foregroundStyle(Tone.status("red"))
                .fixedSize(horizontal: false, vertical: true)
        }
        Text(DatabaseKeyCopy.recoveryPhraseHint)
            .font(.caption)
            .foregroundStyle(.secondary)
        HStack(spacing: Spacing.regular) {
            Spacer()
            if isWorking {
                ProgressView().controlSize(.small)
                Text(DatabaseKeyCopy.unlockingLine)
                    .foregroundStyle(.secondary)
            } else {
                Button(DatabaseKeyCopy.cancelButton, action: onCancel)
                    .buttonStyle(.kitSecondary)
                    .keyboardShortcut(.cancelAction)
                Button(DatabaseKeyCopy.unlockButton, action: onUnlock)
                    .buttonStyle(.kitPrimary)
                    .keyboardShortcut(.defaultAction)
                    .disabled(!canUnlock)
            }
        }
    }

    @ViewBuilder
    private var done: some View {
        Text(DatabaseKeyCopy.unlockedTitle)
            .font(.headline)
        Text(DatabaseKeyCopy.unlockedBody)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
        HStack {
            Spacer()
            Button(DatabaseKeyCopy.continueButton, action: onContinue)
                .buttonStyle(.kitPrimary)
                .keyboardShortcut(.defaultAction)
        }
    }
}
