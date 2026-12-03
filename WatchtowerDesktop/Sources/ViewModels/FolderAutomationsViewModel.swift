import Foundation
import Observation
import WatchtowerCore

/// One row of the Agent Settings screen's Automations section (#2596, spec
/// §5): what a bench folder's state reads as. Built by
/// `FolderAutomationsViewModel.row(folderID:)`; the view only lays it out.
struct FolderAutomationsRow: Equatable {
    static let mainCaption = "New automations are saved here."
    static let sharedCaption = "Applies to every checkout of this repository on this Mac, session worktrees included."
    static let stagedCaption = "Removal staged. Commit it yourself to finish."
    static let untrackedWarning = "Recipes will show up in git status"
    static let trackedHeader = "These recipes are still in git:"
    static let footer = "Only on This Mac writes one line into .git/info/exclude; nothing is written into the repository."

    let folderID: Int64
    let name: String
    /// Secondary lines under the name, in order.
    var captions: [String] = []
    /// Lines in `Tone.warning`.
    var warnings: [String] = []
    /// The row's last failure (a read, a write or a refusal), in `Tone.error`.
    var error: String?
    /// The segment that is on; nil for none (an unknown state).
    var selection: FolderAutomationsMode?
    var showsPicker = false
    var pickerEnabled = false
    /// Tracked recipes the row offers **Remove from Git…** for.
    var stillInGit: [String] = []

    var offersRemove: Bool { !stillInGit.isEmpty }

    /// `git check-ignore -v`'s `source:line:pattern` as "source:line pattern";
    /// any other shape as sent.
    static func rule(_ ignoredBy: String) -> String {
        var from = ignoredBy.startIndex
        while let colon = ignoredBy[from...].firstIndex(of: ":") {
            let next = ignoredBy.index(after: colon)
            let digits = ignoredBy[next...].prefix { $0.isASCII && $0.isNumber }
            if !digits.isEmpty, digits.endIndex < ignoredBy.endIndex, ignoredBy[digits.endIndex] == ":" {
                return "\(ignoredBy[..<digits.endIndex]) \(ignoredBy[ignoredBy.index(after: digits.endIndex)...])"
            }
            from = next
        }
        return ignoredBy
    }

    init(folderID: Int64, name: String, isMain: Bool, state: Result<FolderAutomations, Error>?, error: String?) {
        self.folderID = folderID
        self.name = name
        if isMain { captions.append(Self.mainCaption) }
        switch state {
        case .success(let info): describe(info)
        case .failure(let failure): self.error = failure.localizedDescription
        case nil: break
        }
        if let error { self.error = error }
    }

    private mutating func describe(_ info: FolderAutomations) {
        let rule = info.ignoredBy.map(Self.rule) ?? "another rule"
        defer { if let warning = info.warning, !warning.isEmpty { warnings.append(warning) } }
        switch info.state {
        case .git:
            captions.append("Recipes are committed with the repository.")
            if !info.untracked.isEmpty { warnings.append(Self.untrackedWarning) }
        case .local:
            captions.append("Recipes stay on this Mac: git ignores .watchtower/automations/.")
        case .overridden:
            captions.append("Not ignored: \(rule) wins over Watchtower's line. Recipes still go to git.")
        case .ignoredElsewhere:
            captions.append("Git already ignores it: \(rule)")
        case .notGit:
            captions.append("Not a git repository")
            return
        case .unknown:
            captions.append("Unknown state — update Watchtower")
            showsPicker = true
            return
        }
        captions.append(Self.sharedCaption)
        if !info.stagedRemoval.isEmpty { captions.append(Self.stagedCaption) }
        selection = info.state == .git ? .git : .local
        showsPicker = true
        pickerEnabled = info.state != .ignoredElsewhere
        if info.state == .local || info.state == .ignoredElsewhere { stillInGit = info.tracked }
    }
}

/// The Automations section's state: every live bench folder's answer from
/// `workbench folder automations`, read when the screen appears and again
/// after each write — every live folder, since checkouts of one repository
/// share `.git/info/exclude`. The exclude file is the only truth (spec D7),
/// so nothing is stored; every write goes through the CLI. Only the newest
/// read per folder is published: each read or write takes a generation,
/// and an answer whose generation is no longer current is dropped.
@MainActor
@Observable
final class FolderAutomationsViewModel {
    private let cli: WorkbenchCLI?
    /// The last answer per folder id.
    private(set) var rows: [Int64: Result<FolderAutomations, Error>] = [:]
    /// A write's failure per folder id; the last good state stays shown.
    private(set) var writeErrors: [Int64: String] = [:]
    /// Folders with a write in flight.
    private(set) var busy: Set<Int64> = []
    private var workbenchID: Int64?
    /// Live folders, the main one first.
    private var folders: [WorkbenchFolder] = []
    private var mainID: Int64?
    /// The newest read or write per folder id; older answers are dropped.
    private var generation: [Int64: Int] = [:]

    init(cli: WorkbenchCLI?) {
        self.cli = cli
    }

    /// The rows in screen order.
    var folderRows: [FolderAutomationsRow] { folders.compactMap { row(folderID: $0.id) } }

    func row(folderID: Int64) -> FolderAutomationsRow? {
        guard let folder = folders.first(where: { $0.id == folderID }) else { return nil }
        return FolderAutomationsRow(folderID: folderID, name: folder.name, isMain: folderID == mainID,
                                    state: rows[folderID], error: writeErrors[folderID])
    }

    /// Reads every live folder of the bench, skipping one whose write is in
    /// flight (its write reads it again). Earlier answers stay shown until
    /// their folder's new one arrives — unless the folder moved (`workbench
    /// folder locate` keeps the id): its row is cleared until the new read.
    func load(workbenchID: Int64, folders bench: BenchFolders) async {
        let live = bench.live
        let main = live.filter { $0.id == bench.homeID }
        let paths = Dictionary(folders.map { ($0.id, $0.folderPath) }) { $1 }
        self.workbenchID = workbenchID
        mainID = bench.homeID
        folders = main + live.filter { $0.id != bench.homeID }
        let ids = Set(folders.map(\.id))
        let moved = Set(folders.filter { folder in paths[folder.id].map { $0 != folder.folderPath } ?? false }.map(\.id))
        rows = rows.filter { ids.contains($0.key) && !moved.contains($0.key) }
        writeErrors = writeErrors.filter { ids.contains($0.key) && !moved.contains($0.key) }
        await readAll(skipping: busy)
    }

    /// In Git / Only on This Mac.
    func set(_ mode: FolderAutomationsMode, folderID: Int64) async {
        await write(folderID: folderID) { cli, workbenchID in
            try await cli.folderAutomations(workbenchID: workbenchID, folderID: folderID, set: mode)
        }
    }

    /// **Remove from Git…** once confirmed: stages `git rm --cached` of the
    /// tracked recipes; the owner commits.
    func untrack(folderID: Int64) async {
        await write(folderID: folderID) { cli, workbenchID in
            try await cli.folderAutomations(workbenchID: workbenchID, folderID: folderID, untrack: true)
        }
    }

    private func readAll(skipping: Set<Int64>) async {
        let ids = folders.map(\.id).filter { !skipping.contains($0) }
        await withTaskGroup(of: Void.self) { group in
            for id in ids {
                group.addTask { await self.read(folderID: id) }
            }
        }
    }

    /// Takes the folder's next generation.
    private func begin(_ folderID: Int64) -> Int {
        let next = (generation[folderID] ?? 0) + 1
        generation[folderID] = next
        return next
    }

    private func read(folderID: Int64) async {
        guard let cli, let workbenchID else {
            rows[folderID] = .failure(FolderSuggestionError.noCLI)
            return
        }
        let mine = begin(folderID)
        let answer: Result<FolderAutomations, Error>
        do {
            answer = .success(try await cli.folderAutomations(workbenchID: workbenchID, folderID: folderID))
        } catch {
            if error is CancellationError || Task.isCancelled { return }
            answer = .failure(error)
        }
        guard generation[folderID] == mine else { return }
        rows[folderID] = answer
    }

    /// Runs one write, then re-reads every live folder (the others may share
    /// the exclude file) except those with their own write in flight. A
    /// read started before the write is dropped. A failed or refused write
    /// is the row's error; the state it had stays.
    private func write(
        folderID: Int64, _ call: (WorkbenchCLI, Int64) async throws -> FolderAutomations
    ) async {
        guard !busy.contains(folderID) else { return }
        guard let cli, let workbenchID else {
            writeErrors[folderID] = WorkbenchesViewModel.cliMissingMessage
            return
        }
        busy.insert(folderID)
        defer { busy.remove(folderID) }
        writeErrors[folderID] = nil
        _ = begin(folderID)
        do {
            _ = try await call(cli, workbenchID)
        } catch {
            if error is CancellationError || Task.isCancelled { return }
            writeErrors[folderID] = error.localizedDescription
            return
        }
        await readAll(skipping: busy.subtracting([folderID]))
    }
}
