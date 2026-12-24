import Foundation
import Observation
import WatchtowerCore

/// The done notice after the one-time encryption (db encryption spec §6.5,
/// O11 (a)) and its plaintext backups (§9). AppState owns it, so the notice
/// is kept across launches (the run's key id in UserDefaults until Prepare
/// to move… or ✕) and a delete that is running outlives the notice. Nothing
/// here touches a file: `db plaintext-copies` lists and deletes.
@MainActor @Observable
final class EncryptionDoneCenter {
    /// The key id of the run that encrypted `watchtower.db`; a value of
    /// another type reads as none.
    static let keyIDDefaultsKey = "database.encryptionDone.keyID"

    private(set) var pendingKeyID: String?
    /// The workspace's `dbkey.json`, read at `record` and `refreshCopies`.
    private(set) var sidecar: DatabaseKeySidecar?
    private(set) var copies: [PlaintextCopy] = []
    /// The last refused or failed delete's sentence: the CLI's `message`, or
    /// `DatabaseEncryptionCopy.commandFailedLine` when it gave none (the
    /// details are logged, never shown; ask #1303).
    private(set) var deleteError: String?
    /// The last list of the copies failed, with or without a CLI `message`
    /// (ask #1303): the notice shows `DatabaseEncryptionCopy.commandFailedLine`;
    /// the details, the message included, are logged only. A new delete
    /// clears it, so the sentence never shows twice.
    private(set) var listFailed = false
    /// The running delete, kept so tests can await it.
    @ObservationIgnored private(set) var running: Task<Void, Never>?
    private(set) var isDeleting = false

    /// The live sidecar (`DatabaseKeyRecovery.readSidecar`; AppState wires it).
    @ObservationIgnored var readSidecar: @MainActor () -> DatabaseKeySidecar? = { nil }
    /// Settings → System → Database with the Prepare sheet open
    /// (`AppState.openDatabaseSettings(prepare: true)`; AppState wires it).
    @ObservationIgnored var openPrepare: @MainActor () -> Void = {}

    /// Bumped by every change to `copies`, so a list that finishes after a
    /// delete or a new record does not bring back an older answer.
    @ObservationIgnored private var copiesGeneration = 0
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let cli: any PlaintextCopiesCLI
    @ObservationIgnored private let log: @Sendable (String) -> Void

    init(
        defaults: UserDefaults,
        cli: any PlaintextCopiesCLI,
        log: @escaping @Sendable (String) -> Void = { NSLog("[Watchtower] %@", $0) }
    ) {
        self.defaults = defaults
        self.cli = cli
        self.log = log
        pendingKeyID = defaults.object(forKey: Self.keyIDDefaultsKey) as? String
    }

    var notice: EncryptionDoneNotice? {
        EncryptionDoneNotice.make(
            pendingKeyID: pendingKeyID, sidecar: sidecar, copies: copies, deleteError: deleteError, listFailed: listFailed
        )
    }

    /// The launch step's `done` (a run that encrypted `watchtower.db`): its
    /// key and the copies the run found.
    func record(_ done: EncryptionDone) {
        pendingKeyID = done.keyID
        defaults.set(done.keyID, forKey: Self.keyIDDefaultsKey)
        setCopies(done.copies)
        deleteError = nil
        listFailed = false
        sidecar = readSidecar()
        log("DB encryption done: the notice waits for key \(done.keyID) (\(done.copies.count) plaintext copies)")
    }

    /// Reads the sidecar again and, while the notice is due, lists the
    /// copies with the CLI (a relaunch). No stored key runs nothing.
    func refreshCopies() async {
        sidecar = readSidecar()
        guard notice != nil, running == nil else { return }
        await listCopies()
    }

    /// Prepare to move to a new Mac…: Settings with the Prepare sheet, and
    /// the notice ends.
    func prepare() {
        openPrepare()
        dismiss()
    }

    /// ✕ (and Prepare): the notice ends for good. A running delete goes on
    /// and is logged.
    func dismiss() {
        pendingKeyID = nil
        defaults.removeObject(forKey: Self.keyIDDefaultsKey)
        setCopies([])
        deleteError = nil
        listFailed = false
    }

    /// The confirm's Delete: `db plaintext-copies --delete` over the copies
    /// on screen, in a task this center owns.
    func deleteCopies() {
        guard running == nil, notice != nil, !copies.isEmpty else { return }
        let names = copies.map(\.name)
        deleteError = nil
        listFailed = false
        isDeleting = true
        running = Task { [weak self] in await self?.delete(names) }
    }

    private func delete(_ names: [String]) async {
        defer {
            running = nil
            isDeleting = false
        }
        let answer: PlaintextCopiesDeleteAnswer
        do {
            answer = try await cli.deleteCopies(names)
        } catch {
            log("DB plaintext copies not deleted: \(error.localizedDescription)")
            if pendingKeyID != nil { deleteError = DatabaseEncryptionCopy.commandFailedLine }
            return
        }
        guard answer.ok else {
            let code = answer.error ?? .unknown
            log("DB plaintext copies delete refused (\(code.rawValue)): \(answer.message ?? "no message")")
            if pendingKeyID != nil {
                deleteError = answer.message ?? DatabaseEncryptionCopy.commandFailedLine
            }
            return
        }
        log("DB plaintext copies deleted: \(answer.deleted.joined(separator: ", "))")
        guard pendingKeyID != nil else { return }
        setCopies(copies.filter { !answer.deleted.contains($0.name) })
        await listCopies()
    }

    private func listCopies() async {
        let generation = copiesGeneration
        do {
            let listed = try await cli.listCopies()
            guard generation == copiesGeneration, pendingKeyID != nil else { return }
            setCopies(listed)
            listFailed = false
        } catch {
            log("DB plaintext copies not listed: \(error.localizedDescription)")
            guard generation == copiesGeneration, pendingKeyID != nil else { return }
            listFailed = true
        }
    }

    private func setCopies(_ new: [PlaintextCopy]) {
        copies = new
        copiesGeneration += 1
    }
}
