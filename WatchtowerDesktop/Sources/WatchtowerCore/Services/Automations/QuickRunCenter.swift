import Foundation
import GRDB
import Observation

/// Posts the finish notice of a run started from the "Run Automation…"
/// palette or the tray (spec §12.7), and the failure notices of
/// `AutomationFailureWatch` (#584). Both use one identifier per run.
@MainActor
package protocol AutomationRunNotifying {
    func runFinished(
        name: String,
        status: AutomationRunStatus,
        summary: String,
        error: String,
        automationID: Int64,
        runID: Int64
    )

    /// The daemon turned the automation off by itself; `runID` is its newest
    /// run (the notice shares that run's identifier), nil when it has none.
    func automationDisabled(name: String, reason: String, automationID: Int64, runID: Int64?)

    /// More background failures than `AutomationFailureWatch.coalesceAbove` in one poll.
    func automationsFailed(count: Int)

    /// More disables than `AutomationFailureWatch.coalesceAbove` in one poll.
    func automationsDisabled(count: Int)
}

/// Quick run (spec §12.7): the rows of the "Run Automation…" palette (⌃⌘R)
/// and the tray's "Run automation ▸", what activating one does, and the
/// finish watch of the runs started there. Owned by `AppState`, so a watch
/// survives a closed palette and navigation. A run goes through
/// `automations run <id> --json` like the card's **Run now**; a dimmed row
/// runs nothing (Review Focus 8). The daemon writes the runs from another
/// process, so the watch rides `AutomationsViewModel`'s poll, which calls
/// `checkWatched()` each tick and polls fast while `hasWatchedRuns`.
@MainActor
@Observable
package final class QuickRunCenter {
    package enum Origin: Equatable, Sendable {
        /// `keys`: the key launcher (leader + a key sequence), watched like the palette.
        /// `deck`: a key of the owner's Stream Deck (AGENT-07), watched too.
        case palette, tray, keys, deck
    }

    package enum Outcome: Equatable, Sendable {
        case started(runID: Int64)
        case coalesced(runID: Int64)
        /// A `confirm: true` recipe: `pendingConfirm` is set, nothing ran.
        case askFirst
        /// An unconfirmed recipe: its card opens on the tab, whose banner leads to the editor.
        case openedConfirmation
        /// A disabled or unreadable recipe: its card opens.
        case openedCard(Int64)
        /// A recipe with a run in progress: that run opens on its card.
        case openedRun(Int64)
        case refused(String)
        /// Its start form closed without Run, or another form was up: nothing ran.
        case cancelled
    }

    /// An automation a Stream Deck key names, from one read of the database.
    package struct DeckAutomation: Sendable {
        package let automation: Automation
        /// What `startFromDeck` runs.
        package let row: QuickRunRow
        /// A run of it is queued, running or waiting, a dry run included.
        package let hasActiveRun: Bool
    }

    /// A run started here, watched until it ends.
    package struct WatchedRun: Equatable, Sendable {
        package let automationID: Int64
        package let name: String
        package let origin: Origin
    }

    package private(set) var rows: [QuickRunRow] = []
    /// The `confirm: true` recipe whose "Run “<name>”?" sheet is up.
    package private(set) var pendingConfirm: QuickRunRow?
    /// Where `pendingConfirm` came from: the palette's sheet shows only a
    /// palette one (the tray asks in its own alert).
    package private(set) var pendingOrigin: Origin = .palette
    /// Keyed by run id.
    package private(set) var watched: [Int64: WatchedRun] = [:]
    package var hasWatchedRuns: Bool { !watched.isEmpty }
    /// The last refusal (the CLI's stderr) or failed read.
    package var lastError: String?
    /// Shows the Automations tab; `AppState` points it at its navigation.
    @ObservationIgnored package var showAutomationsTab: () -> Void = {}

    @ObservationIgnored private let dbPool: DatabasePool
    @ObservationIgnored private let viewModel: AutomationsViewModel
    @ObservationIgnored private let notifier: AutomationRunNotifying

    /// Registers itself as `viewModel`'s run watcher (held weakly there).
    /// Runs go through `viewModel.launcher`, the one start-form gate.
    package init(
        dbPool: DatabasePool,
        viewModel: AutomationsViewModel,
        notifier: AutomationRunNotifying
    ) {
        self.dbPool = dbPool
        self.viewModel = viewModel
        self.notifier = notifier
        viewModel.runWatcher = self
    }

    // MARK: - Rows

    /// Re-reads the list and the workbench names (on opening the palette or
    /// the tray menu); this read's failure (either read), nil when both worked.
    @discardableResult
    package func reload() -> String? {
        // Quick run never lists drafts, so the leader path stays light. Accepted
        // cost: this read supersedes a drafts poll still in flight, so a new
        // draft row shows on the tab one poll later.
        viewModel.refresh(drafts: false)
        let listFailure = viewModel.readError
        let namesFailure = rebuildRows() // always rebuilt, the list read failed or not
        return listFailure ?? namesFailure
    }

    /// The workbench names' read failure, also kept in `lastError` unless the
    /// deck started the run: that error is the palette's.
    @discardableResult
    private func rebuildRows(keepsFailure: Bool = true) -> String? {
        do {
            let names = try dbPool.read { db in
                Dictionary(try WorkbenchQueries.fetchAll(db).map { ($0.id, $0.name) }) { first, _ in first }
            }
            rows = QuickRunCatalog.rows(viewModel.items, workbenchNames: names)
            return nil
        } catch {
            let failure = "Could not read workbenches: \(error.localizedDescription)"
            if keepsFailure { lastError = failure }
            rows = QuickRunCatalog.rows(viewModel.items, workbenchNames: [:])
            return failure
        }
    }

    // MARK: - Activate

    /// ↩ or a click on a row. Only a runnable row runs, and a `confirm: true`
    /// one only after `confirmRun()` — unless it has a start form, which is
    /// its confirmation; a dimmed row opens its confirmation sheet or its
    /// card instead. A start form already up comes forward and nothing
    /// starts (D15). "Ask first" and the form are decided from the
    /// automation as it is now, the snapshot the run then uses.
    package func activate(_ row: QuickRunRow, origin: Origin) async -> Outcome {
        switch row.state {
        case .runnable:
            if viewModel.launcher.bringOpenFormForward() { return .cancelled }
            let current: QuickRunRow
            do {
                current = try await dbPool.read { db in try AutomationQueries.fetchAutomation(db, id: row.id) }
                    .map { QuickRunCatalog.current(row, automation: $0) } ?? row
            } catch {
                return refuse("Could not read the automation: \(error.localizedDescription)")
            }
            guard !current.confirmsFirst else {
                pendingConfirm = current
                pendingOrigin = origin
                return .askFirst
            }
            return await start(current, origin: origin)
        case let .running(runID):
            viewModel.open(automationID: row.id, runID: runID)
            showAutomationsTab()
            return .openedRun(runID)
        case .needsConfirmation:
            viewModel.open(automationID: row.id, runID: nil)
            viewModel.pendingConfirmID = row.id
            showAutomationsTab()
            return .openedConfirmation
        case .disabled, .parseError:
            viewModel.open(automationID: row.id, runID: nil)
            showAutomationsTab()
            return .openedCard(row.id)
        }
    }

    // MARK: - Stream Deck

    /// A start form is up, so `startFromDeck` would only bring it forward.
    package var formIsOpen: Bool { viewModel.launcher.formIsOpen }

    /// The automation a deck key names, as it is now; nil when it is gone.
    package func deckAutomation(id: Int64) async throws -> DeckAutomation? {
        try await dbPool.read { db in
            guard let a = try AutomationQueries.fetchAutomation(db, id: id) else { return nil }
            let hasActiveRun = try AutomationQueries.hasActiveRun(db, automationID: id)
            // A start reads neither the group nor the state.
            let blank = QuickRunRow(
                id: id, name: a.name, group: .personal, kind: .manual, asksFirst: false, state: .runnable, lastRun: nil)
            return DeckAutomation(
                automation: a, row: QuickRunCatalog.current(blank, automation: a), hasActiveRun: hasActiveRun)
        }
    }

    /// Runs an automation the owner pressed on the Stream Deck, by the run an
    /// activated row gets. The caller has checked that it may start and that
    /// it does not ask first. `opened` is called before a start form shows, or
    /// comes forward when one is up already; then nothing starts (D15). The
    /// palette's sheet and `lastError` stay as they are: the deck shows its own
    /// outcome, so a start that failed throws its error.
    package func startFromDeck(_ row: QuickRunRow, opened: () -> Void) async throws -> Outcome {
        if viewModel.launcher.formIsOpen {
            opened()
            viewModel.launcher.bringOpenFormForward()
            return .cancelled
        }
        if !row.formUnreadable, !row.inputs.isEmpty { opened() }
        return try await launch(row, origin: .deck)
    }

    // MARK: - Run

    /// **Run** in the "Run “<name>”?" sheet. A refusal keeps the sheet up with `lastError`.
    package func confirmRun() async {
        guard let row = pendingConfirm else { return }
        let outcome = await start(row, origin: pendingOrigin)
        if case .refused = outcome { return }
        if pendingConfirm == row { pendingConfirm = nil }
    }

    /// **Cancel** in the sheet: nothing runs.
    package func cancelConfirm() {
        pendingConfirm = nil
        lastError = nil
    }

    /// "Open Automations" in the palette's Other section.
    package func openAutomations() {
        showAutomationsTab()
    }

    private func start(_ row: QuickRunRow, origin: Origin) async -> Outcome {
        lastError = nil
        do {
            return try await launch(row, origin: origin)
        } catch {
            return refuse(AutomationsViewModel.message(for: error))
        }
    }

    /// `automations run` (after its start form, when it has one), then the finish watch.
    private func launch(_ row: QuickRunRow, origin: Origin) async throws -> Outcome {
        // The log of a press on the deck holds its reason and number only, and the CLI's words can name the automation.
        let logNote = origin == .deck ? "automation #\(row.id), from the Stream Deck" : nil
        guard case let .ran(result) = try await viewModel.quickRun(row.startFormSubject, logNote: logNote) else {
            return .cancelled
        }
        watched[result.runID] = WatchedRun(automationID: row.id, name: row.name, origin: origin)
        viewModel.noteRunStarted()
        rebuildRows(keepsFailure: origin != .deck)
        return result.coalesced ? .coalesced(runID: result.runID) : .started(runID: result.runID)
    }

    private func refuse(_ message: String) -> Outcome {
        lastError = message
        return .refused(message)
    }

    // MARK: - Finish watch

    /// Reads the watched runs by id (not the list's last run, which may
    /// already be a newer one): an ended run posts its notice once and is
    /// dropped; a run whose row is gone (its automation deleted) is dropped
    /// without a notice. A run whose automation the daemon disabled during
    /// it posts nothing here: `AutomationFailureWatch`'s "was disabled"
    /// notice is the one banner (#584).
    package func checkWatched() async {
        guard !watched.isEmpty else { return }
        let ids = Array(watched.keys)
        let automationIDs = Array(Set(watched.values.map(\.automationID)))
        let runs: [AutomationRun]
        let automations: [Int64: Automation]
        do {
            (runs, automations) = try await dbPool.read { db in
                let runs = try AutomationQueries.fetchRuns(db, ids: ids)
                var automations: [Int64: Automation] = [:]
                for id in automationIDs {
                    if let a = try AutomationQueries.fetchAutomation(db, id: id) { automations[id] = a }
                }
                return (runs, automations)
            }
        } catch is CancellationError {
            // The poll was restarted mid-check: no result, not a read failure.
            return
        } catch {
            lastError = "Could not read automation runs: \(error.localizedDescription)"
            return
        }
        let byID = Dictionary(runs.map { ($0.id, $0) }) { first, _ in first }
        // An overlapping check may have handled an id while this one read.
        for id in ids {
            guard let entry = watched[id] else { continue }
            guard let run = byID[id] else {
                watched[id] = nil
                continue
            }
            guard !run.status.isActive else { continue }
            watched[id] = nil
            if let a = automations[entry.automationID], AutomationFailureWatch.disabledItsAutomation(run, a) { continue }
            notifier.runFinished(name: entry.name, status: run.status, summary: run.summary, error: run.error,
                                 automationID: entry.automationID, runID: id)
        }
    }
}
