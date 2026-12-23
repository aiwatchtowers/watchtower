import DesignKit
import SwiftUI
import WatchtowerCore

/// Settings → System → Database (spec §5.8, §8.1): the key's status and the
/// recovery phrase's, with Forget Recovery Phrase… and Prepare to move to a
/// new Mac…. The sheet's state lives in `AppState.databaseRecoveryCenter`,
/// so a phrase on screen survives closing Settings; this view reads the key
/// status and the recovery file again when a create or a forget finishes
/// (`revision`).
///
/// The section always has its status row, a spinner until the first read,
/// and the `.task`, sheet and alert hang on that row: modifiers on a view
/// that is not there never run (an empty `Group` starts no task).
struct DatabaseSettingsSection: View {
    /// Reads the key status and the recovery file; nil when the database's
    /// path does not resolve. Tests pass their own.
    typealias Load = @MainActor () async -> DatabaseSettingsModel?

    let center: DatabaseRecoveryCenter
    var load: Load = { await Self.liveModel() }
    @State private var model: DatabaseSettingsModel?
    @State private var loaded = false
    @State private var confirmsForget = false

    var body: some View {
        Section(DatabaseKeyCopy.settingsSectionTitle) {
            DatabaseSettingsStatusRow(model: model, loaded: loaded)
                .task(id: center.revision) {
                    model = await load()
                    loaded = true
                    center.answerPrepareRequest(model)
                }
                // Home's Create Recovery Phrase… while Settings already shows.
                .onChange(of: center.prepareRequested) {
                    if loaded { center.answerPrepareRequest(model) }
                }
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
            if let model {
                DatabaseSettingsDetailRows(
                    model: model, isForgetting: center.isForgetting,
                    saveFileError: center.saveFileError,
                    onSaveFile: { center.saveRecoveryFile() },
                    onForget: { confirmsForget = true },
                    onPrepare: { center.open(replacing: model.hasRecoveryFile) }
                )
            }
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
    /// database path does not resolve (logged; the status row says the key
    /// could not be read).
    static func liveModel() async -> DatabaseSettingsModel? {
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

/// The section's first row: the status line, a spinner until the first
/// read, or "couldn't read its database key" when the database's path did
/// not resolve.
struct DatabaseSettingsStatusRow: View {
    let model: DatabaseSettingsModel?
    let loaded: Bool

    var body: some View {
        if let model {
            Text(model.statusLine)
                .fixedSize(horizontal: false, vertical: true)
        } else if loaded {
            Text(DatabaseKeyCopy.unreadableTitle).foregroundStyle(.secondary)
        } else {
            ProgressView().controlSize(.small)
        }
    }
}

/// The rows under the status line (mockups §4, Stage 3 mockups 6a): the
/// recovery, restored and key problem lines, then the buttons at the right.
struct DatabaseSettingsDetailRows: View {
    let model: DatabaseSettingsModel
    var isForgetting = false
    var saveFileError: String?
    var onSaveFile: () -> Void = {}
    let onForget: () -> Void
    let onPrepare: () -> Void

    var body: some View {
        if let line = model.recoveryLine {
            Text(line).foregroundStyle(.secondary)
        }
        if let line = model.restoredLine {
            Text(line).foregroundStyle(.secondary)
        }
        if let line = model.keyProblemLine {
            Text(line).foregroundStyle(.secondary)
        }
        if let saveFileError {
            Text(saveFileError)
                .foregroundStyle(Tone.status("red"))
                .fixedSize(horizontal: false, vertical: true)
        }
        if model.showsForget || model.showsPrepare {
            HStack(spacing: Spacing.regular) {
                Spacer()
                if model.showsForget {
                    Button(DatabaseKeyCopy.forgetButton, action: onForget)
                        .buttonStyle(.kitSecondary)
                        .disabled(isForgetting)
                }
                if model.showsSaveFile {
                    Button(DatabaseKeyCopy.saveRecoveryFileButton, action: onSaveFile)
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
