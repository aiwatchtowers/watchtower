import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore

/// Shown in the main window in place of the app when the database's key did
/// not open it (spec §8, §8.1), where `AmbiguousWorkspaceView` shows: the app
/// icon above the title, the variant's text and its buttons, the default one
/// prominent. Start fresh asks first, with Cancel as the default.
struct DatabaseKeyView: View {
    let model: DatabaseKeyScreenModel
    /// A re-open or Start fresh runs: the buttons are off.
    let isWorking: Bool
    /// Why the last Start fresh did not go through.
    let startFreshError: String?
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
            .disabled(isWorking)
            if isWorking {
                ProgressView().controlSize(.small)
            }
            if let startFreshError {
                Text(startFreshError)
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
    }

    private static let confirm = DatabaseKeyScreenModel.startFreshConfirm

    @ViewBuilder
    private func button(_ action: DatabaseKeyScreenModel.Action) -> some View {
        let label = Button(action.title) { tapped(action) }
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
