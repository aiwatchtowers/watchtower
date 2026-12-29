import ChatWire
import Foundation
import GRDB
import os

/// The proposal feed one chat VM composes (the `SkillsCatalog` precedent —
/// one shared piece, composed per VM): observes agent_actions for the bound
/// conversation, and drives Approve/Reject/Retry through the CLI, which is
/// the only status writer (Go owns every transition).
///
/// Every row this feed shows is written by a `watchtower` SUBPROCESS — the
/// chat-mode MCP server inserts proposals mid-turn, `watchtower actions …`
/// transitions them. GRDB `ValueObservation` fires only on the app's own
/// writer connection, so the observation alone would never see any of it
/// (`DigestViewModel`, `ActionStripViewModel`, `CatchUpViewModel`,
/// `TargetWatchesViewModel.refreshEvents` all hit the same wall). Three
/// readers close the gap: `refresh()` after every CLI call, a safety-net
/// poll while started, and the chat VMs' stream-end hook. The observation
/// stays for same-process writes.
@MainActor
@Observable
package final class AgentActionFeed {
    package private(set) var rows: [AgentAction] = [] {
        didSet { if rows != oldValue { onRowsChanged?() } }
    }
    /// The rows changed, whatever view draws them.
    @ObservationIgnored package var onRowsChanged: (() -> Void)?
    package private(set) var inFlight: Set<Int64> = []
    /// The observation delivered its first rows since `start` (a test seam).
    package private(set) var hasObserved = false
    /// Why the last Approve/Reject/Retry on a row failed, keyed by row id —
    /// rendered on that row's card, so a failure shows where the owner
    /// clicked (an SQLITE_BUSY approve leaves the row `pending`, with nothing
    /// on the row itself to say it failed). Cleared when the row's next CLI
    /// call starts.
    package private(set) var rowErrors: [Int64: RowError] = [:]
    /// Failures that belong to no single row: the observation, a refresh, the
    /// outcomes read.
    package var lastError: String?
    /// Runs after every Approve/Reject/Retry with the row as re-read from
    /// disk (nil when it is gone) — the automation editor refreshes the
    /// Automations list once a `save_automation` lands.
    @ObservationIgnored package var onDecision: ((Int64, AgentAction?) -> Void)?

    private let dbPool: DatabasePool
    private let cliRunner: CLIRunnerProtocol?
    /// `watchtower automations wake` (spec §7.4): sent after a decision on a
    /// row an automation run proposed, so the run waiting on it resumes now
    /// rather than on the executor's next poll. Nil = never wake.
    private let automationsWake: (() async throws -> Void)?
    /// Safety-net poll cadence, at the Inbox poll's 30 s: the
    /// turn-boundary refresh is what makes proposals feel immediate, this only
    /// has to catch a turn that never reaches its end. Injectable for tests.
    private let pollInterval: Duration
    /// The cadence while a shown line to an agent waits: the daemon delivers it, and nothing of this app's ends when it
    /// does (the engine's chats have a ticker for it, `chatengine.checkLineWaits`).
    private let linePollInterval: Duration
    private var lineWaits = false
    /// The poll's wait between two refreshes. A seam: tests pass a sleep they
    /// let go of by hand, so nothing in them waits on a clock.
    private let pollSleep: (Duration) async -> Void
    private var observationTask: Task<Void, Never>?
    private var pollTask: Task<Void, Never>?
    private var conversationID: Int64?
    /// Polls only while a view draws its cards (`viewerAppeared`): an embedded panel's chat outlives its panel in the
    /// app's center until the sweep, and a hidden panel has no card to keep fresh (#2595 fix round 1).
    private let pollsOnlyWhileShown: Bool
    private var viewers = 0

    /// Workbench names by id, read with the rows: a chat's workbench-tool proposal pins `workbench_id` in its args,
    /// which its card names by the workbench's name (#2595 carryover 6).
    package private(set) var workbenchNames: [Int64: String] = [:]

    /// One read of what the cards draw.
    private struct Snapshot: Sendable {
        var rows: [AgentAction]
        let workbenchNames: [Int64: String]
        var lineWaits = false
    }

    nonisolated private static func read(_ db: Database, conversationID: Int64) throws -> Snapshot {
        let rows = try AgentActionQueries.fetchByConversation(db, conversationID: conversationID)
        var read = Snapshot(rows: rows, workbenchNames: try WorkbenchQueries.names(db, ids: workbenchIDs(rows)))
        // An applied line to an agent was only queued: its card says what became of it.
        let messages = rows.map(AgentLineState.messageID(of:))
        let lines = try SessionMessageQueries.lineStates(db, ids: Set(messages.compactMap { $0 }))
        for (index, message) in messages.enumerated() {
            guard let line = message.flatMap({ lines[$0] }) else { continue }
            read.rows[index] = rows[index].withLine(text: line.text(), kind: line.kind)
            read.lineWaits = read.lineWaits || line.waits
        }
        return read
    }

    private func show(_ read: Snapshot) {
        rows = read.rows
        workbenchNames = read.workbenchNames
        guard read.lineWaits != lineWaits else { return }
        lineWaits = read.lineWaits
        guard pollTask != nil else { return }
        stopPolling() // its next wait is of the other length
        startPolling()
    }

    /// The workbenches the rows' proposals pin (`workbench_id` in their args): the only names a card asks for.
    /// Only a row that can pin one is decoded (`mayPinWorkbench`); `decode` is the test seam.
    package nonisolated static func workbenchIDs(
        _ rows: [AgentAction],
        decode: (AgentAction) -> Int64? = ActionSummaryLines.workbenchID(of:)
    ) -> Set<Int64> {
        Set(rows.filter(mayPinWorkbench).compactMap(decode))
    }

    /// Go pins `workbench_id` into a chat proposal's stored args (`tools.pinWorkbenchArg`, for a tool that accepts
    /// it): a session-applied call (a built-in or connector call) never carries one, and a row whose args text does
    /// not name the key cannot — neither is decoded (a built-in call's args can be megabytes of file content).
    package nonisolated static func mayPinWorkbench(_ row: AgentAction) -> Bool {
        row.tool != BuiltinCallProposal.tool && !ConnectorCallProposal.isConnectorCall(row)
            && row.argsJSON.contains("\"workbench_id\"")
    }

    /// The poll runs (a test seam: a stopped feed, or a hidden panel's, polls no more).
    package var isPolling: Bool { pollTask != nil }

    /// The verb is kept so the card retries what actually failed: a failed
    /// Reject must never turn into a button that approves.
    package struct RowError: Equatable, Sendable {
        package let verb: String
        package let message: String

        package var isApprove: Bool { verb == "approve" || verb == AgentActionFeed.approveAlwaysVerb }
        /// The failed press was Allow always: its Retry presses Allow always again (#2595).
        package var isApproveAlways: Bool { verb == AgentActionFeed.approveAlwaysVerb }

        package init(verb: String, message: String) {
            self.verb = verb
            self.message = message
        }
    }

    package init(
        dbPool: DatabasePool,
        cliRunner: CLIRunnerProtocol? = nil,
        automationsWake: (() async throws -> Void)? = nil,
        pollInterval: Duration = .seconds(30),
        linePollInterval: Duration = .seconds(5),
        pollsOnlyWhileShown: Bool = false,
        pollSleep: @escaping (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) {
        self.pollsOnlyWhileShown = pollsOnlyWhileShown
        self.dbPool = dbPool
        self.cliRunner = cliRunner
        self.automationsWake = automationsWake
        self.pollInterval = pollInterval
        self.linePollInterval = linePollInterval
        self.pollSleep = pollSleep
    }

    package func start(conversationID: Int64) {
        stop()
        self.conversationID = conversationID
        let pool = dbPool
        observationTask = Task { [weak self] in
            let observation = ValueObservation.tracking { db in
                try Self.read(db, conversationID: conversationID)
            }
            do {
                for try await read in observation.values(in: pool) {
                    guard !Task.isCancelled, let self else { break }
                    self.show(read)
                    if !self.hasObserved { self.hasObserved = true }
                }
            } catch {
                self?.lastError = error.localizedDescription
            }
        }
        if !pollsOnlyWhileShown || viewers > 0 { startPolling() }
    }

    private func startPolling() {
        guard pollTask == nil, conversationID != nil else { return }
        let interval = lineWaits ? min(linePollInterval, pollInterval) : pollInterval
        let pollSleep = pollSleep
        pollTask = Task { [weak self] in
            while !Task.isCancelled {
                await pollSleep(interval)
                guard !Task.isCancelled else { break }
                self?.refresh()
            }
        }
    }

    /// A view drawing this feed's cards appeared: a feed that polls only while shown starts its poll, after a read.
    package func viewerAppeared() {
        viewers += 1
        guard pollsOnlyWhileShown, viewers == 1, conversationID != nil else { return }
        refresh()
        startPolling()
    }

    /// The last view drawing its cards went away: such a feed stops its poll (the observation stays).
    package func viewerDisappeared() {
        viewers = max(0, viewers - 1)
        guard pollsOnlyWhileShown, viewers == 0 else { return }
        stopPolling()
    }

    private func stopPolling() {
        pollTask?.cancel()
        pollTask = nil
    }

    package func stop() {
        observationTask?.cancel()
        observationTask = nil
        stopPolling()
        conversationID = nil
        hasObserved = false
        lineWaits = false
        rows = []
        rowErrors = [:]
    }

    /// One-shot refetch from disk. The only thing that can surface a row a
    /// subprocess wrote: called after every CLI call, on the poll, and by the
    /// chat VMs when a streamed turn ends.
    ///
    /// A read failure keeps the rows it already has — stale cards beat empty
    /// ones — but says so: silently swallowing it leaves the owner looking at
    /// a proposal list that stopped tracking reality with no sign of it.
    package func refresh() {
        guard let conversationID else { return }
        do {
            show(try dbPool.read { db in try Self.read(db, conversationID: conversationID) })
        } catch {
            lastError = error.localizedDescription
        }
    }

    package func cards(forTurn turnID: String) -> [AgentAction] {
        rows.filter { $0.turnID == turnID }
    }

    package var pendingCount: Int { rows.filter(\.isPending).count }

    /// Proposals whose turn has no message to hang a card under — a stream that
    /// failed before any assistant text persisted leaves exactly this. Terminal
    /// rows are dropped: they need no decision, so surfacing them would only be
    /// noise. So is a browser card its own call closed (`failed` and
    /// dismissed). Static and pure so the two chat lists share one rule.
    package static func unattached(rows: [AgentAction], messageTurnIDs: Set<String>) -> [AgentAction] {
        rows.filter {
            !messageTurnIDs.contains($0.turnID) && !$0.isTerminal && !($0.isBrowserCard && !$0.dismissedAt.isEmpty)
        }
    }

    /// `shownArgs` is the row's `args_json` exactly as the card rendered it:
    /// its digest rides `--args-sha256`, and Go refuses the approve when the
    /// stored args are no longer what the owner saw. `patch` carries the
    /// owner's card edits (`actions approve --patch`, e.g. a Slack message's
    /// text); Go merges and approves them in one write.
    package func approve(_ id: Int64, shownArgs: String, patch: String? = nil) async {
        await approve(id, digest: Self.argsSHA256(shownArgs), patch: patch)
    }

    /// The approve of a card drawn from what it showed (`ChatAgentAction.approveDigest`): a row's stored args, or
    /// the digest an approval payload carries while the row is not loaded yet.
    package func approve(_ id: Int64, digest: String, patch: String? = nil) async {
        if let towerDecide {
            await decide("approve", id) { await towerDecide(.approve(argsSHA256: digest, patch: patch), id) }
            return
        }
        let pin = ["--args-sha256", digest]
        await run("approve", id: id, extra: pin + (patch.map { ["--patch", $0] } ?? []))
        await startWatchingIfTrack(id)
    }

    /// Allow always on a chat's built-in call (#2595): the approve pinned to the digest the card showed, with the
    /// rule its card offers saved in the same write (`actions approve --always`, or `inbox.act` `always`). A rule Go
    /// could not save still allows the call once; the row's `result_json` carries the rule's error, which the card's
    /// closed line shows ("Allowed once — the rule was not saved: …").
    package func approveAlways(_ id: Int64, digest: String) async {
        if let towerDecide {
            await decide(Self.approveAlwaysVerb, id) { await towerDecide(.approveAlways(argsSHA256: digest), id) }
            return
        }
        await run("approve", id: id, extra: ["--args-sha256", digest, "--always"], errorVerb: Self.approveAlwaysVerb)
    }

    /// The row error's verb of a failed Allow always (`RowError.isApproveAlways`).
    nonisolated package static let approveAlwaysVerb = "approveAlways"

    /// The verb of a failed `tracks start` after an approved `create_track`:
    /// its error shows on the applied card.
    nonisolated package static let startVerb = "start"
    nonisolated package static let notWatchedPrefix = "Approved, but the track is not watched yet: "

    /// An approved (or retried) `create_track` that applied: the owner's press is the
    /// confirmation, so its track is watched now (`tracks start`, C3 ruling:
    /// the tools layer only creates the row). A failure shows on the card;
    /// the track keeps **Start Watching**. Any other row, or an approve that
    /// did not apply, starts nothing.
    private func startWatchingIfTrack(_ id: Int64) async {
        guard rowErrors[id] == nil, let runner = cliRunner ?? ProcessCLIRunner.makeDefault() else { return }
        do {
            let row = try await dbPool.read { db in try AgentActionQueries.fetch(db, id: id) }
            guard let row, row.tool == "create_track", row.status == "applied",
                  case let .track(trackID)? = row.destination else { return }
            _ = try await AutomationsCLI(runner: runner).trackStart(trackID)
        } catch {
            rowErrors[id] = RowError(verb: Self.startVerb,
                                     message: Self.notWatchedPrefix + AutomationsViewModel.message(for: error))
        }
    }

    /// Hex sha256 of the args text's UTF-8 bytes — Go `tools.ArgsSHA256` over
    /// the stored `args_json`.
    package static func argsSHA256(_ argsJSON: String) -> String {
        ChatAgentAction.digest(of: argsJSON)
    }

    package func reject(_ id: Int64) async {
        if let towerDecide {
            await decide("reject", id) { await towerDecide(.reject, id) }
            return
        }
        await run("reject", id: id)
    }

    /// Re-runs `apply` for a `failed`/`approved` row. `force` reclaims a row
    /// stranded in `executing` (`actions apply --force`): an Inbox target
    /// button's **Try again** on a stuck row, the owner's press.
    package func retry(_ id: Int64, force: Bool = false) async {
        if let towerDecide {
            // Go's retry reclaims a row stranded in executing itself.
            await decide("apply", id) { await towerDecide(.retry, id) }
            return
        }
        await run("apply", id: id, extra: force ? ["--force"] : [])
        await startWatchingIfTrack(id)
    }

    /// Dismiss on a session call whose outcome is unknown
    /// (`ConnectorCallProposal.awaitsDismissal`): `actions dismiss` stamps
    /// `dismissed_at`, which takes it off the Inbox badge.
    package func dismiss(_ id: Int64) async {
        if let towerDecide {
            await decide("dismiss", id) { await towerDecide(.dismiss, id) }
            return
        }
        await run("dismiss", id: id)
    }

    /// A decision the tower makes (`inbox.act` approval verbs, mobile Inbox
    /// spec §5.1): the Inbox's own feed sets `towerDecide`; the chat's
    /// feeds leave it nil and run `watchtower actions …`.
    package enum TowerDecision: Equatable, Sendable {
        case approve(argsSHA256: String, patch: String?)
        /// Approve with the card's Allow always rule (`ActParams.always`).
        case approveAlways(argsSHA256: String)
        case reject, retry, dismiss
    }

    /// Sends a decision through the tower and returns the failure's
    /// sentence, or nil once it landed. Go then also starts watching an
    /// approved `create_track` and wakes the automations executor.
    @ObservationIgnored package var towerDecide: (@MainActor (TowerDecision, Int64) async -> String?)?

    /// The tower's twin of `run`: the row busy meanwhile, its own error kept
    /// on its card, then a read. A second press while the first is on its way
    /// sends nothing.
    private func decide(_ verb: String, _ id: Int64, _ send: () async -> String?) async {
        guard !inFlight.contains(id) else { return }
        rowErrors[id] = nil
        lastError = nil
        inFlight.insert(id)
        if let failure = await send() { rowErrors[id] = RowError(verb: verb, message: failure) }
        inFlight.remove(id)
        refresh()
        onDecision?(id, rows.first { $0.id == id })
    }

    /// The rows "Approve all" covers. A session-applied call is left to its
    /// own card, which offers Approve only while its chat session holds it
    /// and the call is readable. A Slack send is left to its own
    /// **Approve & send** too: the owner's text edits and workspace pick live
    /// on its card, and a bulk approve of the stored args would drop them. So is a
    /// browser card, which needs the owner's option, and a tool approved word for word (`wholeTextTools`), whose card
    /// may offer no Approve. `ApproveAllRow.turn` counts the same rows.
    package func bulkApprovable(forTurn turnID: String) -> [AgentAction] {
        cards(forTurn: turnID).filter {
            $0.isPending && !$0.isSessionApplied && $0.tool != SlackSendProposal.tool && !$0.isBrowserCard
                && !ChatAgentAction.wholeTextTools.contains($0.tool)
        }
    }

    /// One owner gesture over several rows: each row keeps its own error, so a
    /// failure on row 1 still shows on its card after row 2 succeeds.
    package func approveAllPending(forTurn turnID: String) async {
        for row in bulkApprovable(forTurn: turnID) {
            await approve(row.id, shownArgs: row.argsJSON)
        }
    }

    /// Outcomes decided or executed after `after`, rendered for the model.
    /// nil when there is no floor (first turn) or nothing changed.
    ///
    /// A read failure returns nil AND records the error rather than passing an
    /// empty list off as "nothing was decided" — telling the model no decision
    /// landed on a proposal the owner did approve is worse than saying nothing.
    /// `statusOnly`: see `AgentToolsContract.actionsSinceLastTurnBlock`.
    package func outcomesBlock(after: Date?, statusOnly: Bool = false) -> String? {
        guard let after, let conversationID else { return nil }
        let floor = Self.timestampString(after)
        do {
            let decided = try dbPool.read { db in
                try AgentActionQueries.fetchDecidedAfter(db, conversationID: conversationID, after: floor)
            }
            return AgentToolsContract.actionsSinceLastTurnBlock(decided, statusOnly: statusOnly)
        } catch {
            lastError = error.localizedDescription
            return nil
        }
    }

    /// The outcomes a turn's prompt opens with.
    package func outcomesBlock(for input: ChatTurnInput) -> String? {
        outcomesBlock(after: input.previousOwnerMessageAt, statusOnly: input.leavesOutLocalText)
    }

    package static func timestampString(_ date: Date) -> String {
        let fmt = DateFormatter()
        fmt.locale = Locale(identifier: "en_US_POSIX")
        fmt.timeZone = TimeZone(identifier: "UTC")
        fmt.dateFormat = "yyyy-MM-dd'T'HH:mm:ss'Z'"
        return fmt.string(from: date)
    }

    /// The `--json` envelope of `actions approve|apply|propose`. `error`
    /// surfaces regardless of `ok`/`applied_ok`, so an approve/apply that
    /// exits 0 but failed to execute still reports.
    package struct Envelope: Decodable {
        /// A missing `ok` / `applied_ok` reads as true: only an explicit false is a failure.
        package let ok: Bool
        package let appliedOK: Bool
        package let error: String?

        enum CodingKeys: String, CodingKey {
            case ok, error
            case appliedOK = "applied_ok"
        }

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            ok = try c.decodeIfPresent(Bool.self, forKey: .ok) ?? true
            appliedOK = try c.decodeIfPresent(Bool.self, forKey: .appliedOK) ?? true
            error = try c.decodeIfPresent(String.self, forKey: .error)
        }
    }

    /// Clears only this row's error: another row's failure stays on its card.
    /// `lastError` is reset too — the `refresh()` below re-reports a read that
    /// still fails.
    private func run(_ verb: String, id: Int64, extra: [String] = [], errorVerb: String? = nil) async {
        guard !inFlight.contains(id) else { return }
        let failedVerb = errorVerb ?? verb
        rowErrors[id] = nil
        lastError = nil
        guard let runner = cliRunner ?? ProcessCLIRunner.makeDefault() else {
            rowErrors[id] = RowError(verb: failedVerb, message: CLIRunnerError.binaryNotFound.localizedDescription)
            return
        }
        inFlight.insert(id)
        var completed = false
        do {
            let data = try await runner.run(args: ["actions", verb, String(id)] + extra + ["--json"])
            completed = true
            if let env = try? JSONDecoder().decode(Envelope.self, from: data),
               let err = env.error, !err.isEmpty {
                rowErrors[id] = RowError(verb: failedVerb, message: err)
            }
        } catch CLIRunnerError.nonZeroExit(Self.stateMovedExit, _) {
            // Exit 3 (an Inbox button's row): the row's state moved under
            // the press — a newer proposal is open. Not an error: the
            // refresh below draws the state the row is in now.
            completed = true
        } catch {
            rowErrors[id] = RowError(verb: failedVerb, message: error.localizedDescription)
        }
        inFlight.remove(id)
        // The CLI wrote on its own connection; the observation will never fire
        // for it (TargetWatchesViewModel.refreshEvents precedent).
        refresh()
        onDecision?(id, rows.first { $0.id == id })
        if completed { await wakeIfAutomationRun(id) }
    }

    /// Wakes on any call the CLI completed, an envelope error included: an
    /// approve whose apply failed still moved the row, and a spurious wake
    /// only costs the executor one early poll. The row is read from disk —
    /// the strip's feed has no conversation, so `rows` never holds it. A
    /// failed read or wake is logged and never reported as the decision
    /// failing: the decision landed, the run resumes on its next poll anyway.
    private func wakeIfAutomationRun(_ id: Int64) async {
        guard let automationsWake else { return }
        do {
            let contextType = try await dbPool.read { db in try AgentActionQueries.contextType(db, id: id) }
            guard contextType == Self.automationRunContext else { return }
            try await automationsWake()
        } catch {
            Self.log.error("automations wake after deciding action \(id) failed: \(error.localizedDescription, privacy: .public)")
        }
    }

    nonisolated package static let automationRunContext = "automation_run"
    /// `actions propose|apply`'s exit code for "the button's state moved"
    /// (Go AGENT-05 refusals); every other refusal exits 1.
    nonisolated package static let stateMovedExit: Int32 = 3
    private static let log = Logger(subsystem: "com.watchtower.desktop", category: "agent-actions")
}
