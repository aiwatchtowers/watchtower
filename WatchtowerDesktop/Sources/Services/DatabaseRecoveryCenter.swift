import AppKit
import Foundation
import Observation
import WatchtowerCore

/// Settings → System → Database's actions (spec §5.8, §8.1): Prepare to move
/// to a new Mac and Forget Recovery Phrase. Owned by `AppState`, so a phrase
/// on screen survives closing Settings or its window: reopening shows the
/// sheet again, and only Done drops it. Quitting drops it too; the file then
/// holds a phrase nobody saw, and the sheet offers Replace.
///
/// Every write to the workspace goes through the CLI (`RecoveryCLI`); Save
/// Recovery File… only copies the sealed file to the place the owner picks. The phrase lives in `state` and, after Copy, on the
/// pasteboard marked concealed until the two-minute clear.
@MainActor
@Observable
final class DatabaseRecoveryCenter {
    /// How long a copied phrase may stay on the pasteboard.
    static let pasteboardLifetime = Duration.seconds(120)

    private(set) var state = PrepareMoveModel.State.closed
    /// Bumped when a create or a forget finishes: the recovery file may have
    /// changed, so Settings reads its lines again. Never carries the phrase.
    private(set) var revision = 0
    /// Home's Create Recovery Phrase… asked Settings to open the Prepare
    /// sheet; the Database section answers it once it has read its lines.
    private(set) var prepareRequested = false
    /// Forget runs; its button is off.
    private(set) var isForgetting = false
    /// Forget's refusal, the CLI's sentence; the confirm shows it again,
    /// even after Settings was closed meanwhile.
    private(set) var forgetError: String?
    /// Why the last Save Recovery File… did not go through.
    private(set) var saveFileError: String?

    /// The running create, kept so tests can await it.
    @ObservationIgnored private(set) var creating: Task<Void, Never>?
    /// The running forget, kept so tests can await it.
    @ObservationIgnored private(set) var forgetting: Task<Void, Never>?
    /// The pending two-minute clear, kept so tests can await it.
    @ObservationIgnored private(set) var pendingClear: Task<Void, Never>?
    /// The pasteboard's change count after the last Copy, until it is
    /// cleared (or found replaced).
    @ObservationIgnored private var copiedCount: Int?

    @ObservationIgnored private let cli: any RecoveryCLI
    @ObservationIgnored private let pasteboard: any ConcealedPasteboard
    @ObservationIgnored private let sleep: @Sendable (Duration) async throws -> Void
    /// Seams: the save panel and the copy.
    @ObservationIgnored var pickDestination: @MainActor () -> URL? = { RecoveryFilePanels.save() }
    @ObservationIgnored var saveFile: @MainActor (URL) throws -> Void = { try AppState.saveRecoveryFile(to: $0) }

    init(
        cli: any RecoveryCLI,
        pasteboard: any ConcealedPasteboard,
        sleep: @escaping @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) }
    ) {
        self.cli = cli
        self.pasteboard = pasteboard
        self.sleep = sleep
    }

    /// Prepare to move to a new Mac…: the intro, or the phrase still waiting
    /// for Done.
    func open(replacing: Bool) {
        saveFileError = nil
        state.open(replacing: replacing)
    }

    /// Sets or withdraws a request to open the Prepare sheet
    /// (`AppState.openDatabaseSettings(prepare:)`).
    func requestPrepare(_ requested: Bool) {
        prepareRequested = requested
    }

    /// The Database section has read its lines: a pending request opens the
    /// Prepare sheet when Prepare is offered (a `mac` key that loads), and
    /// is cleared either way, so it opens at most once.
    func answerPrepareRequest(_ model: DatabaseSettingsModel?) {
        guard prepareRequested else { return }
        prepareRequested = false
        guard let model, model.showsPrepare else { return }
        open(replacing: model.hasRecoveryFile)
    }

    /// Cancel on the intro, Close on an error, or the sheet dismissed: the
    /// phrase and the running create stay.
    func close() {
        state.close()
    }

    /// Create (or Replace) Recovery Phrase: runs `db key recovery create`.
    /// Refused while a forget runs: the two never overlap, whatever the UI
    /// lets through (the Home card opens the sheet from outside Settings).
    func create() {
        guard !isForgetting, state.start() else { return }
        creating = Task { [cli] in
            let result: Result<RecoveryCreateAnswer, RecoveryCLIError>
            do {
                result = .success(try await cli.create())
            } catch let error as RecoveryCLIError {
                result = .failure(error)
            } catch {
                result = .failure(.launchFailure(error))
            }
            self.state.finish(result)
            self.revision += 1
        }
    }

    /// Done: the phrase goes. A copy already on the pasteboard is still
    /// cleared by its own timer.
    func acknowledge() {
        state.acknowledge()
        saveFileError = nil
    }

    /// Save Recovery File…, in Settings and under a new phrase.
    func saveRecoveryFile() {
        guard let destination = pickDestination() else { return }
        do {
            try saveFile(destination)
            saveFileError = nil
        } catch {
            saveFileError = DatabaseRecoveryFile.message(for: error)
        }
    }

    /// The Forget confirm's Forget: runs `forget()` in a task the center
    /// owns, so its progress and refusal outlive the Settings view.
    /// Refused while a create runs (the sheet's working state).
    func startForget() {
        guard !isForgetting, state != .working else { return }
        isForgetting = true
        forgetError = nil
        forgetting = Task {
            defer { self.isForgetting = false }
            do {
                try await self.forget()
            } catch {
                NSLog("[Watchtower] forget recovery phrase did not go through")
                self.forgetError = (error as? RecoveryCLIError)?.message
                    ?? RecoveryCLIError.launchFailure(error).message
            }
        }
    }

    /// The refusal was read (the confirm closed).
    func dismissForgetError() {
        forgetError = nil
    }

    /// Forget Recovery Phrase: `db key recovery forget`. Throws
    /// `RecoveryCLIError`.
    func forget() async throws {
        defer { revision += 1 }
        _ = try await cli.forget()
    }

    /// Copy: the phrase onto the pasteboard, marked concealed, cleared after
    /// two minutes unless something else was copied meanwhile.
    func copyPhrase() {
        guard case .phrase(let phrase) = state else { return }
        let written = pasteboard.write(phrase)
        copiedCount = written
        pendingClear = Task { [sleep] in
            do {
                try await sleep(Self.pasteboardLifetime)
            } catch {
                return
            }
            self.clearCopy(ifStill: written)
        }
    }

    /// The app is quitting: a copied phrase still on the pasteboard goes now
    /// rather than outliving the two minutes (`TrayAppDelegate`'s
    /// `applicationWillTerminate`). Something copied since stays.
    func clearCopyNow() {
        guard let copiedCount else { return }
        clearCopy(ifStill: copiedCount)
    }

    /// Clears the pasteboard if it still holds the copy that wrote `count`.
    /// A later Copy owns the clear from then on.
    private func clearCopy(ifStill count: Int) {
        guard copiedCount == count else { return }
        copiedCount = nil
        if pasteboard.changeCount == count { pasteboard.clear() }
    }
}

/// `NSPasteboard.general` with the `org.nspasteboard.ConcealedType` marker
/// (nspasteboard.org), which clipboard managers skip, and kept to this Mac
/// (`.currentHostOnly`: Universal Clipboard never carries the phrase to
/// another device). No timer: the center clears it. Tests pass a private
/// named pasteboard, never the owner's.
struct GeneralConcealedPasteboard: ConcealedPasteboard {
    static let concealedType = NSPasteboard.PasteboardType("org.nspasteboard.ConcealedType")

    var board = NSPasteboard.general

    func write(_ string: String) -> Int {
        // Spec §10 (the phrase on the pasteboard): this Mac only, no Universal Clipboard.
        board.prepareForNewContents(with: .currentHostOnly)
        board.declareTypes([.string, Self.concealedType], owner: nil)
        board.setString(string, forType: .string)
        board.setData(Data(), forType: Self.concealedType)
        return board.changeCount
    }

    var changeCount: Int { board.changeCount }

    func clear() {
        board.clearContents()
    }
}

/// The installed `watchtower`, found at each call: a CLI installed after
/// launch is used, and none found is a sentence, never a silent no-op.
struct InstalledRecoveryCLI: RecoveryCLI {
    func create() async throws -> RecoveryCreateAnswer {
        try await runner().create()
    }

    func forget() async throws -> RecoveryForgetAnswer {
        try await runner().forget()
    }

    func unlock(phrase: String) async throws -> RecoveryUnlockAnswer {
        try await runner().unlock(phrase: phrase)
    }

    private func runner() throws -> RecoveryCLIRunner {
        guard let runner = RecoveryCLIRunner.makeDefault() else {
            throw RecoveryCLIError.launch(DatabaseKeyCopy.recoveryCLINotFound)
        }
        return runner
    }
}
