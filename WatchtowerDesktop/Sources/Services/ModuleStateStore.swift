import Foundation
import GRDB
import Observation
import WatchtowerCore

/// What Remove has to ask before anything is turned off (spec §2.3, screen 31).
enum RemovalPreview: Equatable {
    case none
    /// `losesJiraComments`: Stream Digests goes off while Jira is connected.
    case ask([FeatureDependents.Dependent], losesJiraComments: Bool)
    case failed(String)

    var dependents: [FeatureDependents.Dependent] {
        if case .ask(let dependents, _) = self { return dependents }
        return []
    }

    var losesJiraComments: Bool {
        if case .ask(_, let loses) = self { return loses }
        return false
    }

    /// Whether the owner, having seen this, has seen all that `current` says.
    func covers(_ current: Self) -> Bool {
        let seen = Set(dependents.map(\.id))
        return current.dependents.allSatisfy { seen.contains($0.id) }
            && (losesJiraComments || !current.losesJiraComments)
    }
}

enum RemovalResult: Equatable {
    case removed
    case notRemoved(String)
}

/// Whether each module is set up, removed or waiting for the owner, app-wide:
/// every window and screen reads this one store, which reads `module_state`
/// and is its only writer (spec Part 2).
///
/// Nothing is said about any module until four things have each been read
/// once: the features list, the connected sources, readiness and
/// `module_state` with the first outputs marked in it (spec C32). Only the
/// removal marks are known from the start (`isRemoved`).
@MainActor
@Observable
final class ModuleStateStore {
    enum Presence: Equatable {
        case unknown, notSetUp, closedByOrganization, gettingReady, setUp, removed
    }

    /// What the store reads and does outside its table; `AppState` builds it.
    struct Environment {
        var featuresRead: () -> Bool
        var sourcesRead: () -> Bool
        /// `ReadinessCenter.inputs` with the switches and sources as they are now.
        var inputs: () -> ReadinessInputs?
        var policy: () -> ManagedPolicy
        /// Turn on for several features; the reason it did not land, or nil.
        var turnOn: ([String]) async -> String?
        /// The daemon's restart after a switch went off; on failure it shows
        /// the app-wide banner itself and throws.
        var restart: () async throws -> Void
        /// Opens a step that is not a switch.
        var open: (ModuleStep, ModuleRow) -> Void
        /// Why this module may not be removed now, or nil.
        var removalBlocker: (ModuleRow) -> String? = { _ in nil }
        /// A module was removed: its open tab closes.
        var onRemoved: (ModuleRow) -> Void = { _ in }
        var now: () -> Date = { Date() }
    }

    /// nil until `module_state` was read.
    private var states: [ModuleID: ModuleState]?
    /// The first outputs are marked in `states`.
    private var outputsRead = false
    /// Digests' tab lists a decision.
    private(set) var holdsDecisions = false
    /// The module a Try or a Remove runs for.
    private(set) var busy: Set<ModuleID> = []
    /// Why the last Try or Remove of a module did not land.
    private(set) var errors: [ModuleID: String] = [:]

    @ObservationIgnored private let environment: Environment
    @ObservationIgnored private let manager: FeatureManagerService
    @ObservationIgnored private var pool: DatabasePool?
    /// The Remove that runs now: the next one waits for it. Two modules that
    /// share a switch would otherwise each see the other still there, and
    /// nobody would turn it off (spec D31).
    @ObservationIgnored private var lastRemove: Task<RemovalResult, Never>?
    /// The writer connection's change count behind `states`: an older
    /// transaction's answer never overwrites a newer one's.
    @ObservationIgnored private var appliedVersion = -1
    @ObservationIgnored private var isBringingBack = false
    /// The features list was loaded during a round of `bringBackTurnedOn`.
    @ObservationIgnored private var listLoadedMeanwhile = false
    /// What `removalBlocker` last said about each module it refused.
    @ObservationIgnored private var refusals: [ModuleID: String] = [:]

    init(manager: FeatureManagerService, environment: Environment) {
        self.manager = manager
        self.environment = environment
    }

    /// Reads the marks at once, before the main screen shows, so the tab of a
    /// removed module does not flash. After a failed read the first outputs
    /// bring them.
    func start(pool: DatabasePool) {
        stop()
        self.pool = pool
        do {
            apply(try pool.read(Self.read))
        } catch {
            NSLog("ModuleStateStore: reading the modules' marks: %@", error.localizedDescription)
        }
    }

    func stop() {
        pool = nil
        appliedVersion = -1
        if states != nil { states = nil }
        if outputsRead { outputsRead = false }
        if holdsDecisions { holdsDecisions = false }
    }

    // MARK: - Reading

    func presence(_ id: ModuleID) -> Presence {
        guard environment.featuresRead(), environment.sourcesRead(), outputsRead,
              let inputs = environment.inputs(), let states else { return .unknown }
        let state = states[id] ?? ModuleState()
        if state.setUpAt != nil { return .setUp }
        if state.removedAt != nil { return .removed }
        switch ModuleNeeds.evaluate(ModuleTable.row(id), inputs, policy: environment.policy()) {
        case nil: return .gettingReady
        case .closed: return .closedByOrganization
        case .step: return .notSetUp
        }
    }

    /// By the mark alone, so it is known before `presence` is.
    func isRemoved(_ id: ModuleID) -> Bool {
        guard let state = states?[id] else { return false }
        return state.removedAt != nil && state.setUpAt == nil
    }

    /// Offered to the owner, in the table's order; the ones the organization
    /// closed are left out (spec D30).
    var notSetUp: [ModuleRow] { ModuleTable.rows.filter { presence($0.id) == .notSetUp } }

    /// By the marks alone, as `isRemoved`: Bring Back needs no other read.
    var removed: [ModuleRow] { ModuleTable.rows.filter { isRemoved($0.id) } }

    /// The first missing step; nil unless the module is not set up and open to the owner.
    func tryModule(_ id: ModuleID) -> ModuleStep? {
        guard presence(id) == .notSetUp, let inputs = environment.inputs(),
              case .step(let step) = ModuleNeeds.evaluate(ModuleTable.row(id), inputs, policy: environment.policy())
        else { return nil }
        return step
    }

    // MARK: - Try

    /// What Try does besides its own step, said before the press: the switch
    /// it turns on brings a removed Digests back.
    func tryNote(_ id: ModuleID) -> String? {
        guard isRemoved(.digests), case .turnOn(let ids) = tryModule(id), ids.contains(ModuleTable.slackDigestsID) else { return nil }
        return "Try also brings back Digests."
    }

    /// Does the module's next step. Never opens a macOS panel by itself.
    func runTry(_ id: ModuleID) async {
        guard !busy.contains(id), let step = tryModule(id) else { return }
        errors[id] = nil
        guard case .turnOn(let ids) = step else {
            environment.open(step, ModuleTable.row(id))
            return
        }
        busy.insert(id)
        defer { busy.remove(id) }
        errors[id] = await environment.turnOn(ids)
    }

    // MARK: - Remove

    /// What the dialog has to say; asks the Feature Manager and changes
    /// nothing. A failure is also in `errors`.
    func removalDependents(_ id: ModuleID) async -> RemovalPreview {
        guard !busy.contains(id) else { return .failed(AppState.featureChangesBusy) }
        busy.insert(id)
        defer { busy.remove(id) }
        let preview = await readDependents(id)
        if case .failed(let reason) = preview { errors[id] = reason } else { errors[id] = nil }
        return preview
    }

    private func readDependents(_ id: ModuleID) async -> RemovalPreview {
        guard isRemovable(id) else { return .none }
        if let blocked = refusal(id) { return .failed(blocked) }
        let own = switchesToTurnOff(id)
        guard !own.isEmpty else { return .none }
        guard !manager.isApplying else { return .failed(AppState.featureChangesBusy) }
        await manager.load()
        if let error = manager.loadError { return .failed(error) }

        let on = own.filter(isOn)
        var found: [FeatureDependents.Dependent] = []
        for switchID in on {
            guard let dependents = await manager.dependents(of: switchID) else {
                return .failed(manager.loadError ?? Self.dependentsUnread)
            }
            found += dependents.filter { dependent in
                !own.contains(dependent.id) && !OnboardingFeaturePlan.alwaysOnFeatureIDs.contains(dependent.id)
                    && !found.contains { $0.id == dependent.id }
            }
        }
        let losesJiraComments = on.contains(Self.streamDigestsID) && environment.inputs()?.connected.jira == true
        return found.isEmpty && !losesJiraComments ? .none : .ask(found, losesJiraComments: losesJiraComments)
    }

    /// Turns off what has to go off, then marks the module. The dependants go
    /// first and the module's own switches last, so after any failure one of
    /// its own is still on and Remove can be pressed again (plan decision 32).
    ///
    /// `asked` is what the owner saw before answering: only the dependants
    /// named there go off, and when more would be affected by now nothing is
    /// changed (spec C33).
    func remove(_ id: ModuleID, withDependents: Bool, asked: RemovalPreview = .none) async -> RemovalResult {
        guard !busy.contains(id) else { return .notRemoved(AppState.featureChangesBusy) }
        busy.insert(id)
        defer { busy.remove(id) }
        let previous = lastRemove
        let task = Task {
            _ = await previous?.value
            return await performRemove(id, withDependents: withDependents, asked: asked)
        }
        lastRemove = task
        let result = await task.value
        if case .notRemoved(let reason) = result { errors[id] = reason } else { errors[id] = nil }
        return result
    }

    private func performRemove(_ id: ModuleID, withDependents: Bool, asked: RemovalPreview) async -> RemovalResult {
        let row = ModuleTable.row(id)
        guard isRemovable(id) else { return .notRemoved(Self.notRemovable(row)) }
        let own = switchesToTurnOff(id)
        if !own.isEmpty {
            let current = await readDependents(id)
            if case .failed(let reason) = current { return .notRemoved(reason) }
            guard asked.covers(current) else { return .notRemoved(Self.changedMeanwhile) }
            dropStaged(own)
            let dependents = withDependents ? asked.dependents.map(\.id) : []
            if let reason = await turnOff(dependents + own) { return .notRemoved(reason) }
        }
        // Asked again: something may have been opened since the dialog.
        if let blocked = refusal(id) { return .notRemoved(blocked) }
        let at = timestamp
        do {
            let marked = try await write { db in try ModuleStateQueries.remove(db, id, at: at) }
            guard marked else { return .notRemoved(Self.notRemovable(row)) }
        } catch {
            return .notRemoved(Self.reason(error))
        }
        environment.onRemoved(row)
        return .removed
    }

    private func refusal(_ id: ModuleID) -> String? {
        let reason = environment.removalBlocker(ModuleTable.row(id))
        refusals[id] = reason
        return reason
    }

    /// Asks again about every refusal on screen, so its reason goes once it
    /// no longer holds. The error of an action itself stays.
    func recheckRefusals() {
        for (id, reason) in refusals where errors[id] == reason {
            let now = refusal(id)
            if now != reason { errors[id] = now }
        }
    }

    /// Clears the mark only: the module comes back off, with Try. The reason
    /// it did not land, or nil.
    @discardableResult
    func bringBack(_ id: ModuleID) async -> String? {
        do {
            try await write { db in try ModuleStateQueries.bringBack(db, id) }
            errors[id] = nil
            return nil
        } catch {
            let reason = Self.reason(error)
            errors[id] = reason
            return reason
        }
    }

    /// The modules `ModuleStateQueries.withOutput` found: the new ones are
    /// marked set up, removed or not. The first call also makes `presence` known.
    /// It comes with every readiness tick, so what another process wrote (a
    /// decision, a deleted terminal) and a return that failed are looked at
    /// here too.
    func outputsChanged(_ found: Set<ModuleID>) async {
        guard let pool else { return }
        recheckRefusals()
        let new = states.map { states in found.filter { states[$0]?.setUpAt == nil } } ?? found
        if outputsRead, new.isEmpty {
            await readDecisions(pool)
        } else {
            await markSetUp(new, in: pool)
        }
        await bringBackTurnedOn()
    }

    private func markSetUp(_ new: Set<ModuleID>, in pool: DatabasePool) async {
        let at = timestamp
        do {
            try await write { db in
                let known = try ModuleStateQueries.fetch(db)
                for id in ModuleID.allCases where new.contains(id) && known[id]?.setUpAt == nil {
                    try ModuleStateQueries.markSetUp(db, id, at: at)
                }
            }
            if self.pool === pool, !outputsRead { outputsRead = true }
        } catch {
            // Nothing is claimed about a module on a failed write; the next tick tries again.
            NSLog("ModuleStateStore: marking modules set up: %@", error.localizedDescription)
        }
    }

    private func readDecisions(_ pool: DatabasePool) async {
        do {
            let holds = try await pool.read { try IdeaQueries.holdsDecisions($0) }
            if self.pool === pool, holds != holdsDecisions { holdsDecisions = holds }
        } catch {
            NSLog("ModuleStateStore: looking for decisions: %@", error.localizedDescription)
        }
    }

    // MARK: - A removed module turned on

    /// After every load of the features list.
    func featuresListLoaded() {
        listLoadedMeanwhile = true
        Task { await bringBackTurnedOn() }
    }

    /// Clears the mark of every removed module whose switch is on (spec C130).
    /// A list loaded during a round gets a round of its own: a second switch
    /// may be on in it. After a failure the next readiness tick tries again.
    func bringBackTurnedOn() async {
        guard !isBringingBack else { return }
        isBringingBack = true
        defer { isBringingBack = false }
        repeat {
            listLoadedMeanwhile = false
            await bringBackRound()
        } while listLoadedMeanwhile
    }

    /// The manager's list may have been read before Remove, so a fresh one
    /// has to say the same; the fresh one may be late, so the manager's has to
    /// say it still.
    private func bringBackRound() async {
        guard pool != nil, !removedButOn(in: manager.features).isEmpty else { return }
        do {
            let fresh = try await manager.readList()
            let back = removedButOn(in: fresh).intersection(removedButOn(in: manager.features))
            guard !back.isEmpty else { return }
            try await write { db in
                for id in back { try ModuleStateQueries.bringBack(db, id) }
            }
            for id in back { errors[id] = nil }
        } catch {
            NSLog("ModuleStateStore: bringing modules back: %@", Self.reason(error))
        }
    }

    /// Of a switch that several modules have, it counts only when all of them
    /// are removed. None while a change of the switches is on its way.
    private func removedButOn(in features: [FeatureInfo]) -> Set<ModuleID> {
        guard !manager.isApplying else { return [] }
        let on = Set(features.filter { $0.state == "enabled" }.map(\.id))
        let back = ModuleTable.rows.filter { row in
            row.switchIDs.contains { switchID in
                on.contains(switchID) && ModuleTable.rows.allSatisfy {
                    !$0.switchIDs.contains(switchID) || (isRemoved($0.id) && !busy.contains($0.id))
                }
            }
        }
        return Set(back.map(\.id))
    }

    // MARK: - Pieces

    private var timestamp: Int64 { Int64(environment.now().timeIntervalSince1970) }

    private struct Marks: Sendable {
        let states: [ModuleID: ModuleState]
        let holdsDecisions: Bool
    }

    nonisolated private static func read(_ db: Database) throws -> Marks {
        Marks(states: try ModuleStateQueries.fetch(db), holdsDecisions: try IdeaQueries.holdsDecisions(db))
    }

    private func apply(_ marks: Marks) {
        if marks.states != states { states = marks.states }
        if marks.holdsDecisions != holdsDecisions { holdsDecisions = marks.holdsDecisions }
    }

    /// One transaction: the change and the table as it left it, so `states`
    /// never lags behind a write that landed.
    private func write<T: Sendable>(_ change: @escaping @Sendable (Database) throws -> T) async throws -> T {
        guard let pool else { throw NoDatabase() }
        let (value, marks, version) = try await pool.write { db in
            let value = try change(db)
            return (value, try Self.read(db), db.totalChangesCount)
        }
        if self.pool === pool, version >= appliedVersion {
            appliedVersion = version
            apply(marks)
        }
        return value
    }

    private struct NoDatabase: LocalizedError {
        var errorDescription: String? { "The database is not open" }
    }

    /// Remove is offered only while the module is not set up (spec §2.3).
    private func isRemovable(_ id: ModuleID) -> Bool {
        [.notSetUp, .closedByOrganization].contains(presence(id))
    }

    /// The module's own switches, without one it shares with a module that
    /// is still there (spec D31).
    private func switchesToTurnOff(_ id: ModuleID) -> [String] {
        ModuleTable.row(id).switchIDs.filter { switchID in
            ModuleTable.rows.allSatisfy { other in
                other.id == id || !other.switchIDs.contains(switchID) || presence(other.id) == .removed
            }
        }
    }

    private func isOn(_ switchID: String) -> Bool {
        manager.features.contains { $0.id == switchID && $0.state == "enabled" }
    }

    /// Judges by the switches as a fresh read shows them, not by the error
    /// slot: a daemon that did not restart does not keep the module (its
    /// banner is `restart`'s), a switch that stayed on does.
    private func turnOff(_ ids: [String]) async -> String? {
        let result = await manager.disableNow(ids, restart: environment.restart)
        if result.busy { return AppState.featureChangesBusy }
        let failure = manager.loadError
        if failure != nil {
            // The slot holds the switch's or the restart's failure, and the
            // list may be from before it: read it again.
            await manager.load()
            if let error = manager.loadError { return error }
        }
        let stillOn = ids.filter(isOn)
        guard !stillOn.isEmpty else { return nil }
        return Self.partlyOff(off: titles(result.disabled), stillOn: titles(stillOn), reason: failure ?? "")
    }

    /// A change of these switches staged in Settings and not saved: a later
    /// Save would turn a removed module on again.
    private func dropStaged(_ ids: [String]) {
        for id in ids {
            manager.pending.removeValue(forKey: id)
            manager.applyWithDependents.remove(id)
        }
    }

    private func titles(_ ids: [String]) -> [String] {
        ids.map { id in manager.features.first { $0.id == id }?.title ?? id }
    }

    /// The database's own words, without the SQL that GRDB adds.
    static func reason(_ error: Error) -> String {
        (error as? DatabaseError)?.message ?? error.localizedDescription
    }

    private static let streamDigestsID = "stream-digests"
    static let changedMeanwhile = "What this turns off has changed. Press Remove again."
    private static let dependentsUnread = "The list of dependent features could not be read"

    private static func notRemovable(_ row: ModuleRow) -> String {
        "\(row.name) is in use now, so it was not removed."
    }

    static func partlyOff(off: [String], stillOn: [String], reason: String) -> String {
        let done = off.isEmpty ? "" : "Turned off: \(off.joined(separator: ", ")). "
        let text = done + "Still on: \(stillOn.joined(separator: ", "))."
        return reason.isEmpty ? text : "\(text) \(reason)"
    }
}
