import DesignKit
import SwiftUI
import WatchtowerCore

/// Settings → System → Database (spec §5.8, §8.1): the key's status and the
/// recovery phrase's, with Forget Recovery Phrase… and Prepare to move to a
/// new Mac…. The sheet's state lives in `AppState.databaseRecoveryCenter`,
/// so a phrase on screen survives closing Settings; this view reads the key
/// status and the recovery file again when a create or a forget finishes
/// (`revision`).
struct DatabaseSettingsSection: View {
    @ObservedObject var center: DatabaseRecoveryCenter
    @State private var model: DatabaseSettingsModel?
    @State private var confirmsForget = false

    var body: some View {
        Group {
            if let model {
                DatabaseSettingsSectionContent(
                    model: model, isForgetting: center.isForgetting,
                    onForget: { confirmsForget = true },
                    onPrepare: { center.open(replacing: model.hasRecoveryFile) }
                )
            }
        }
        .task(id: center.revision) { model = await Self.load() }
        .sheet(isPresented: Binding(get: { center.state.isPresented }, set: { if !$0 { center.close() } })) {
            PrepareMoveSheet(center: center)
        }
        .alert(DatabaseKeyCopy.forgetConfirmTitle, isPresented: forgetConfirmShown) {
            Button(DatabaseKeyCopy.forgetConfirmButton, role: .destructive) { center.startForget() }
            // Cancel is the default (spec §8.1), as in the Start fresh confirm:
            // one Enter never forgets the phrase.
            Button(DatabaseKeyCopy.cancelButton, role: .cancel) {}
                .keyboardShortcut(.defaultAction)
        } message: {
            Text(center.forgetError ?? DatabaseKeyCopy.forgetConfirmMessage)
        }
    }

    /// The confirm shows when Forget… is pressed, and again with the CLI's
    /// sentence when the forget is refused (the center keeps it).
    private var forgetConfirmShown: Binding<Bool> {
        Binding(
            get: { confirmsForget || center.forgetError != nil },
            set: { shown in
                guard !shown else { return }
                confirmsForget = false
                center.dismissForgetError()
            }
        )
    }

    /// The live workspace's key status and recovery file; nil when its
    /// database path does not resolve (the section then stays hidden).
    private static func load() async -> DatabaseSettingsModel? {
        let path: String
        do {
            path = try DatabaseManager.resolveDBPath()
        } catch {
            NSLog("[Watchtower] database settings not read: %@", error.localizedDescription)
            return nil
        }
        // The key is cached once the database opened; the first read may
        // still reach the Keychain, so it stays off the main thread.
        let status = await Task.detached { DatabaseKeyStore.shared.status(forDatabaseAt: path) }.value
        return DatabaseSettingsModel(status: status, recovery: AppState.readRecoveryFileState())
    }
}

/// The section's lines and buttons (mockups §4): the label lines on the
/// left, the buttons at the right under them.
struct DatabaseSettingsSectionContent: View {
    let model: DatabaseSettingsModel
    var isForgetting = false
    let onForget: () -> Void
    let onPrepare: () -> Void

    var body: some View {
        Section(DatabaseKeyCopy.settingsSectionTitle) {
            Text(model.statusLine)
                .fixedSize(horizontal: false, vertical: true)
            if let line = model.recoveryLine {
                Text(line).foregroundStyle(.secondary)
            }
            if let line = model.restoredLine {
                Text(line).foregroundStyle(.secondary)
            }
            if model.showsForget || model.showsPrepare {
                HStack(spacing: Spacing.regular) {
                    Spacer()
                    if model.showsForget {
                        Button(DatabaseKeyCopy.forgetButton, action: onForget)
                            .buttonStyle(.kitSecondary)
                            .disabled(isForgetting)
                    }
                    if model.showsPrepare {
                        Button(DatabaseKeyCopy.prepareButton, action: onPrepare)
                            .buttonStyle(.kitSecondary)
                    }
                }
            }
        }
    }
}
