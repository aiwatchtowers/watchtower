import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore

/// Shown in the main window in place of the app when the database's key did
/// not open it (spec §8, §8.1), where `AmbiguousWorkspaceView` shows: the app
/// icon above the title, the variant's text and its buttons, the default one
/// prominent. Start fresh and Restore Unencrypted Copy… ask first, with
/// Cancel as the default.
struct DatabaseKeyView: View {
    let model: DatabaseKeyScreenModel
    /// A re-open or Start fresh runs: the buttons are off.
    let isWorking: Bool
    /// Why the last Start fresh, or the last picked recovery file, did not
    /// go through.
    let startFreshError: String?
    /// Restore Unencrypted Copy…'s center (R13): its confirm, its working
    /// state ("Restoring…", the buttons off) and its refusal under the
    /// buttons. Nil where no restore can show.
    var restore: DatabaseRestoreCenter?
    /// Every button but Start fresh, whose confirm the view runs itself
    /// (Restore Unencrypted Copy…'s confirm shows from `restore`'s phase).
    let onAction: (DatabaseKeyScreenModel.Action) -> Void

    @State private var confirmingStartFresh = false

    /// The app icon's side, as on the update window.
    private static let iconSide: CGFloat = 48

    var body: some View {
        VStack(spacing: Spacing.medium) {
            // The bundle's icon by name: no `NSApp` needed (nil in tests).
            Image(nsImage: NSImage(named: NSImage.applicationIconName) ?? NSImage())
                .resizable()
                .frame(width: Self.iconSide, height: Self.iconSide)
                .accessibilityHidden(true)
            Text(model.title)
                .font(.headline)
            if let body = model.body {
                Text(body)
                    .foregroundStyle(.secondary)
            }
            if let secondary = model.secondary {
                Text(secondary)
                    .font(.caption)
                    .foregroundStyle(.tertiary)
                    .textSelection(.enabled)
            }
            HStack(spacing: Spacing.regular) {
                ForEach(model.actions, id: \.self) { action in
                    button(action)
                }
            }
            // Four buttons (R9 with Restore) are wider than the text column:
            // the row keeps every title whole rather than squeeze one.
            .fixedSize()
            if isRestoring {
                HStack(spacing: Spacing.compact) {
                    ProgressView().controlSize(.small)
                    Text(DatabaseEncryptionCopy.restoringLine)
                        .foregroundStyle(.secondary)
                }
            } else if isWorking {
                ProgressView().controlSize(.small)
            }
            if let errorLine = startFreshError ?? restore?.errorLine {
                Text(errorLine)
                    .font(.callout)
                    .foregroundStyle(Tone.status("red"))
                    .textSelection(.enabled)
            }
        }
        .multilineTextAlignment(.center)
        .fixedSize(horizontal: false, vertical: true)
        .frame(maxWidth: PaneWidth.narrowPage)
        .padding(Spacing.page)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .alert(Self.confirm.title, isPresented: $confirmingStartFresh) {
            Button(Self.confirm.confirmTitle, role: .destructive) { onAction(.startFresh) }
            Button(Self.confirm.cancelTitle, role: .cancel) {}
                .keyboardShortcut(.defaultAction)
        } message: {
            Text(Self.confirm.message)
        }
        // Only the buttons end the confirm: Escape presses Cancel.
        .alert(Self.restoreConfirm.title, isPresented: Binding(get: { restore?.isConfirming ?? false }, set: { _ in })) {
            Button(Self.restoreConfirm.confirmTitle) { restore?.confirmRestore() }
            Button(Self.restoreConfirm.cancelTitle, role: .cancel) { restore?.cancelConfirm() }
                .keyboardShortcut(.defaultAction)
        } message: {
            Text(Self.restoreConfirm.message)
        }
    }

    private static let confirm = DatabaseKeyScreenModel.startFreshConfirm
    private static let restoreConfirm = DatabaseKeyScreenModel.restoreConfirm

    private var isRestoring: Bool { restore?.isRestoring ?? false }

    @ViewBuilder
    private func button(_ action: DatabaseKeyScreenModel.Action) -> some View {
        // A restore that runs keeps Quit: the quit ends its child
        // (`terminateLaunchDatabaseStepsForQuit`), resumed next launch.
        let label = Button(action.title) { tapped(action) }
            .disabled(isWorking || (isRestoring && action != .quit))
        if action == model.defaultAction {
            label
                .buttonStyle(.kitPrimary)
                .keyboardShortcut(.defaultAction)
        } else {
            label.buttonStyle(.kitSecondary)
        }
    }

    private func tapped(_ action: DatabaseKeyScreenModel.Action) {
        if action == .startFresh {
            confirmingStartFresh = true
        } else {
            onAction(action)
        }
    }
}
