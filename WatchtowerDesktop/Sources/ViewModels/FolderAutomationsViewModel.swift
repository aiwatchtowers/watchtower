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
    static let readingCaption = "Reading…"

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
    /// **Remove from Git…** can be pressed (off while any write runs).
    var removeEnabled = true
    /// Tracked recipes the row offers **Remove from Git…** for.
    var stillInGit: [String] = []
    /// No answer yet: neither a state nor an error.
    var isLoading = false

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
        isLoading = state == nil && self.error == nil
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

/// What the section shows in place of its rows, if anything.
enum FolderAutomationsPlaceholder: Equatable {
    /// The bench's folders or their states are still being read.
    case loading
    /// The bench has no live folder.
    case empty
    /// The bench's folders could not be read.
    case failed(String)

    static let emptyText = "No folders on this bench."

    /// `folders` is the bench as read (nil until read), `foldersError` why
    /// it could not be read, `rows` the rows the model has so far.
    static func of(folders: BenchFolders?, foldersError: String?, rows: [FolderAutomationsRow]) -> Self? {
        guard let folders else { return foldersError.map(Self.failed) ?? .loading }
        if folders.live.isEmpty { return .empty }
        return rows.isEmpty ? .loading : nil
    }
}

/// The Automations section's state: every live bench folder's answer from
/// `workbench folder automations`, read when the screen appears, when the
/// bench's folders change and after each write — every live folder, since
/// checkouts of one repository share `.git/info/exclude`. The exclude file
/// is the only truth (spec D7), so nothing is stored; every write goes
/// through the CLI.
///
/// Two rules keep the answers in order: one write at a time for the whole
/// section (every row's controls are off while it runs), and one refresh
/// generation for the whole section — each refresh reserves the next one
/// before it reads anything, and only the newest refresh publishes.
@MainActor
@Observable
final class FolderAutomationsViewModel {
    private let cli: WorkbenchCLI?
    /// The last answer per folder id.
    private(set) var rows: [Int64: Result<FolderAutomations, Error>] = [:]
    /// A write's failure per folder id.
    private(set) var writeErrors: [Int64: String] = [:]
    /// A failed read of a folder that had a good answer: the answer stays
    /// and this is the row's error, until a read succeeds.
    private(set) var readErrors: [Int64: String] = [:]
    /// The folder whose write is running; nil when none is.
    private(set) var writing: Int64?
    private var workbenchID: Int64?
    /// Live folders, the main one first.
    private var folders: [WorkbenchFolder] = []
    private var mainID: Int64?
    /// The newest refresh; an older one's answers are dropped.
    private var refreshGeneration = 0
    /// A load arrived while a write ran; the write refreshes once more.
    private var pendingReload = false

    init(cli: WorkbenchCLI?) {
        self.cli = cli
    }

    /// The rows in screen order.
    var folderRows: [FolderAutomationsRow] { folders.compactMap { row(folderID: $0.id) } }

    func row(folderID: Int64) -> FolderAutomationsRow? {
        guard let folder = folders.first(where: { $0.id == folderID }) else { return nil }
        var row = FolderAutomationsRow(folderID: folderID, name: folder.name, isMain: folderID == mainID,
                                       state: rows[folderID], error: writeErrors[folderID] ?? readErrors[folderID])
        if writing != nil {
            row.pickerEnabled = false
            row.removeEnabled = false
        }
        return row
    }

    /// Takes the bench's live folders and reads them all. Earlier answers
    /// stay shown until the new ones arrive — unless the folder moved
    /// (`workbench folder locate` keeps the id): its row is cleared.
    func load(workbenchID: Int64, folders bench: BenchFolders) async {
        let live = bench.live
        let main = live.filter { $0.id == bench.homeID }
        let paths = Dictionary(folders.map { ($0.id, $0.folderPath) }) { $1 }
        self.workbenchID = workbenchID
        mainID = bench.homeID
        folders = main + live.filter { $0.id != bench.homeID }
        let kept = Set(folders.filter { folder in paths[folder.id].map { $0 == folder.folderPath } ?? true }.map(\.id))
        rows = rows.filter { kept.contains($0.key) }
        writeErrors = writeErrors.filter { kept.contains($0.key) }
        readErrors = readErrors.filter { kept.contains($0.key) }
        if writing != nil {
            // Supersede the refresh in flight: an old-path answer must not
            // refill a row cleared above.
            refreshGeneration &+= 1
            pendingReload = true
            return
        }
        await refreshAll()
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

    /// Reads every live folder; supersedes any refresh in flight. The
    /// generation is reserved here, before any read starts.
    private func refreshAll() async {
        let generation = refreshGeneration &+ 1
        refreshGeneration = generation
        guard let cli, let workbenchID else {
            for folder in folders { rows[folder.id] = .failure(FolderSuggestionError.noCLI) }
            return
        }
        let ids = folders.map(\.id)
        await withTaskGroup(of: Void.self) { group in
            for id in ids {
                group.addTask { await self.read(folderID: id, workbenchID: workbenchID, cli: cli, generation: generation) }
            }
        }
    }

    private func read(folderID: Int64, workbenchID: Int64, cli: WorkbenchCLI, generation: Int) async {
        let answer: Result<FolderAutomations, Error>
        do {
            answer = .success(try await cli.folderAutomations(workbenchID: workbenchID, folderID: folderID))
        } catch {
            if error is CancellationError || Task.isCancelled { return }
            answer = .failure(error)
        }
        guard generation == refreshGeneration else { return }
        switch (answer, rows[folderID]) {
        case (.failure(let error), .success?):
            readErrors[folderID] = error.localizedDescription
        default:
            rows[folderID] = answer
            readErrors[folderID] = nil
        }
        // A good read after the write is done replaces that write's error;
        // the write's own refresh keeps it.
        if case .success = answer, writing == nil { writeErrors[folderID] = nil }
    }

    /// Runs one write while no other runs, then reads every live folder
    /// again (the others may share the exclude file), and once more if a
    /// load came in meanwhile; the lock holds until those refreshes are done. A failed or refused write is that row's error.
    private func write(
        folderID: Int64, _ call: (WorkbenchCLI, Int64) async throws -> FolderAutomations
    ) async {
        guard writing == nil else { return }
        guard let cli, let workbenchID else {
            writeErrors[folderID] = WorkbenchesViewModel.cliMissingMessage
            return
        }
        writing = folderID
        defer { writing = nil }
        writeErrors[folderID] = nil
        do {
            // The CLI reads the folder again after writing: a fresh answer.
            rows[folderID] = .success(try await call(cli, workbenchID))
            readErrors[folderID] = nil
        } catch {
            if !(error is CancellationError || Task.isCancelled) {
                writeErrors[folderID] = error.localizedDescription
            }
        }
        if Task.isCancelled { return }
        // A load during the CLI call is covered by this refresh.
        pendingReload = false
        await refreshAll()
        // A load that came in meanwhile (new folders, a moved path) is read
        // before the lock lets go.
        while pendingReload, !Task.isCancelled {
            pendingReload = false
            await refreshAll()
        }
    }
}
