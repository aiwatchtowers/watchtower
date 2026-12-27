import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface

// MARK: - Catch-Up absence-recap ViewModel
//
// Drives the recap document UX: a list of persisted `catchup_recaps` rows on the
// left, one rendered recap on the right. Building and regenerating are delegated
// to `watchtower catchup run` (which owns the window resolution, the coverage
// top-up and the compose call); acknowledge is Go's `catchup.acknowledge`
// tower command (#1170 Task 12), the CATCHUP-01 write.

/// The window a build covers. `auto` is the default and passes no flags at all,
/// leaving the CLI to resolve "since I was last caught up".
enum CatchUpWindowChoice: Hashable {
    case auto
    case today
    case yesterday
    case threeDays
    case week
    case custom(from: Date, to: Date)

    /// The presets offered by the segmented control, in order. `.custom` is
    /// reached through the range pickers instead.
    static let presets: [Self] = [.auto, .today, .yesterday, .threeDays, .week]

    /// Window flags for `catchup run`. Auto is the *absence* of window flags —
    /// passing one would override the last-acknowledged start the CLI computes.
    var cliArguments: [String] {
        switch self {
        case .auto: []
        case .today: ["--preset", "today"]
        case .yesterday: ["--preset", "yesterday"]
        case .threeDays: ["--preset", "3d"]
        case .week: ["--preset", "week"]
        case let .custom(from, to):
            ["--from", Self.iso.string(from: from), "--to", Self.iso.string(from: to)]
        }
    }

    var title: String {
        switch self {
        case .auto: "Auto"
        case .today: "Today"
        case .yesterday: "Yesterday"
        case .threeDays: "3 days"
        case .week: "Week"
        case .custom: "Range"
        }
    }

    /// RFC 3339 — what `catchup run --from/--to` parses (`catchup.ParseWindowTime`).
    /// Pinned to UTC like its sibling `CatchUpQueries.isoFormatter`, so the offset
    /// the CLI parses is stated explicitly rather than inherited from the host.
    private static let iso: ISO8601DateFormatter = {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime]
        formatter.timeZone = TimeZone(identifier: "UTC")
        return formatter
    }()
}

@MainActor
@Observable
final class CatchUpViewModel {
    var recaps: [CatchUpRecap] = []
    var selected: CatchUpRecap?
    /// True while a `catchup run` child process is alive (build or regen).
    var isBuilding = false
    var error: String?
    var windowChoice: CatchUpWindowChoice = .auto
    /// Where the next auto window starts — `period_to` of the most recently
    /// acknowledged recap, nil when nothing has been acknowledged yet. Reloaded
    /// with the list, so acknowledging moves the caption immediately.
    var autoWindowStart: Date?

    /// Called after the recap rows changed in a way the rest of the app cannot
    /// observe: a `catchup run` CHILD PROCESS' writes (invisible to GRDB's
    /// ValueObservation, which only sees this process') and the acknowledge that
    /// clears the sidebar badge. Injected by AppState — the `onTargetActivity`
    /// precedent — rather than reaching for the counts VM from here.
    var onRecapsChanged: (() async -> Void)?

    private let dbPool: DatabasePool
    private var observationTask: Task<Void, Never>?
    private var pollTask: Task<Void, Never>?
    /// Re-reads the list once the oldest `building` row passes
    /// `CatchUpRecap.staleBuildingAfter`, so a run that died while the app was
    /// open flips to failed (with Retry) instead of spinning until relaunch.
    private var staleRecheckTask: Task<Void, Never>?

    /// One-shot: the next `apply` selects the newest recap instead of keeping the
    /// current selection. Set when a build or regen starts, consumed by the first
    /// `apply` that follows — which is the poll that first sees the CLI's
    /// `building` row, so the operator watches the recap they just asked for build
    /// itself. Ordinary polls keep the selection put.
    private var selectNewestOnNextApply = false

    /// Poll cadence while `catchup run` is building. GRDB ValueObservation cannot
    /// see writes from the separate CLI process, so the list needs a periodic
    /// reload to surface the `building` row and its transition to ready/failed.
    private let pollInterval: Duration = .seconds(1)

    /// The clock the stale-`building` projection reads, and the sleep the
    /// stale recheck waits with (it returns once its task is cancelled);
    /// tests drive both.
    @ObservationIgnored private let now: @Sendable () -> Date
    @ObservationIgnored private let sleep: @Sendable (Duration) async -> Void

    /// The acknowledge press through the tower and its row state.
    let presses: TowerPresses

    init(
        dbPool: DatabasePool,
        tower: (any TowerSending)? = nil,
        now: @escaping @Sendable () -> Date = { Date() },
        sleep: @escaping @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) {
        self.dbPool = dbPool
        self.now = now
        self.sleep = sleep
        presses = TowerPresses(tower: tower)
        presses.reread = { [weak self] in
            await self?.reload()
            await self?.onRecapsChanged?()
        }
    }

    // MARK: - Loading

    /// Observes the recap list. Idempotent — safe to call on every `onAppear`.
    func startObserving() {
        guard observationTask == nil else { return }
        let pool = dbPool
        let now = now
        observationTask = Task { [weak self] in
            do {
                for try await recaps in CatchUpQueries.observeRecaps(now: now).values(in: pool) {
                    guard !Task.isCancelled, let self else { break }
                    await self.apply(recaps)
                }
            } catch {
                await MainActor.run { self?.error = error.localizedDescription }
            }
        }
    }

    /// One-shot reload from disk, applied exactly the way the observation does.
    /// Used by the build-time poll, after a CLI run, and after acknowledging,
    /// because cross-process writes are invisible to ValueObservation.
    func reload() async {
        do {
            let at = now()
            let recaps = try await dbPool.read { try CatchUpQueries.fetchRecaps($0, now: at) }
            await apply(recaps)
        } catch {
            self.error = error.localizedDescription
        }
    }

    private func apply(_ recaps: [CatchUpRecap]) async {
        self.recaps = recaps
        scheduleStaleRecheck()
        do {
            autoWindowStart = try await dbPool.read { try CatchUpQueries.autoWindowStart($0) }
        } catch {
            // Keep the previous value on a transient read failure — blanking it
            // would read as "you have never been caught up".
            print("CatchUp: autoWindowStart read failed (keeping previous): \(error)")
        }
        // A run just started: jump to the newest row, which is the one it is
        // producing. Without this the pane would keep rendering the previous recap
        // for the whole build and the operator would have to find the new one.
        if selectNewestOnNextApply, let newest = recaps.first {
            selectNewestOnNextApply = false
            selected = newest
            return
        }
        // Re-point the selection at the freshest copy of the selected row (so an
        // acknowledge or a finished build flips its state in place); fall back to
        // the newest recap when the selection is gone or nothing is selected yet.
        if let current = selected, let fresh = recaps.first(where: { $0.id == current.id }) {
            selected = fresh
        } else {
            selected = recaps.first
        }
    }

    private func scheduleStaleRecheck() {
        staleRecheckTask?.cancel()
        staleRecheckTask = nil
        guard let due = recaps.compactMap(\.staleAt).min() else { return }
        // One second past the threshold: the projection flips strictly after it.
        let delay = max(due.timeIntervalSince(now()), 0) + 1
        let sleep = sleep
        staleRecheckTask = Task { [weak self] in
            await sleep(.seconds(delay))
            guard !Task.isCancelled, let self else { return }
            await self.reload()
        }
    }

    /// Test seam for the one-shot select-newest flag: the production setter is
    /// `run`, which spawns a CLI process a unit test must not.
    func markSelectNewestForTesting() {
        selectNewestOnNextApply = true
    }

    private func startPolling() {
        guard pollTask == nil else { return }
        let interval = pollInterval
        pollTask = Task { [weak self] in
            while !Task.isCancelled {
                try? await Task.sleep(for: interval)
                guard !Task.isCancelled, let self else { break }
                await self.reload()
            }
        }
    }

    private func stopPolling() {
        pollTask?.cancel()
        pollTask = nil
    }

    // MARK: - Build / regenerate

    /// One `watchtower catchup …` invocation: its argv plus the two per-command
    /// rules the shared run lifecycle needs. A value rather than three arguments
    /// at each call site so those rules are testable without spawning the child
    /// process (the `failureMessage` precedent).
    struct CLIRun: Equatable {
        let arguments: [String]
        let failureLabel: String
        /// False for commands that print plain text rather than the `--json`
        /// run envelope.
        let parseEnvelope: Bool
        /// Whether the pane should jump to the row this run produces. Build and
        /// regenerate produce exactly the recap the operator is waiting for.
        /// Feedback does NOT: its regen — only when the comment turns out to be
        /// a presentation correction — must not yank the pane off the recap
        /// being rated.
        let selectNewest: Bool
    }

    nonisolated static func buildRun(window: CatchUpWindowChoice) -> CLIRun {
        CLIRun(arguments: ["catchup", "run", "--json"] + window.cliArguments,
               failureLabel: "Catch-up failed", parseEnvelope: true, selectNewest: true)
    }

    nonisolated static func regenerateRun(recapID: Int, comment: String) -> CLIRun {
        var args = ["catchup", "run", "--json", "--regen", String(recapID)]
        if !comment.isEmpty {
            args.append(contentsOf: ["--comment", comment])
        }
        return CLIRun(arguments: args, failureLabel: "Regenerate failed",
                      parseEnvelope: true, selectNewest: true)
    }

    nonisolated static func feedbackRun(recapID: Int, topicIndex: Int, rating: Int, comment: String) -> CLIRun {
        var args = [
            "catchup", "feedback", String(recapID),
            "--topic", String(topicIndex),
            "--rating", rating >= 0 ? "up" : "down"
        ]
        if !comment.isEmpty {
            args.append(contentsOf: ["--comment", comment])
        }
        return CLIRun(arguments: args, failureLabel: "Feedback failed",
                      parseEnvelope: false, selectNewest: false)
    }

    /// Builds a recap for the chosen window. The CLI inserts the `building` row
    /// itself, so the poll surfaces it while composing runs.
    func build() {
        run(Self.buildRun(window: windowChoice))
    }

    /// Rebuilds the selected recap's window as a new row carrying `regen_of_id`,
    /// optionally steered by a correction. Also the Retry action on a failed recap.
    func regenerate(comment: String) {
        guard let recap = selected else { return }
        run(Self.regenerateRun(recapID: recap.id, comment: comment))
    }

    /// Every CLI call this VM makes is a potential strong-tier AI run, so they
    /// all share one lifecycle: `isBuilding` (which gates every trigger in the
    /// UI, so a second click can't launch a second concurrent run), the 1 s poll,
    /// an authoritative reload once the child process is done, and the
    /// badge-refresh hook — the child's writes are invisible to this process'
    /// observations.
    private func run(_ spec: CLIRun, onSuccess: @escaping @MainActor () -> Void = {}) {
        guard let cliPath = Constants.findCLIPath() else {
            error = "Watchtower CLI not found"
            return
        }
        isBuilding = true
        error = nil
        if spec.selectNewest {
            selectNewestOnNextApply = true
        }
        startPolling()

        Task.detached {
            let result = await Self.runCLI(path: cliPath, arguments: spec.arguments)
            // This VM runs its own Process wrapper rather than ProcessCLIRunner
            // (a duplication kept deliberately for now), so it has to log the
            // child's stderr itself: `failureMessage` turns it into one line of
            // UI text the next reload replaces, and the crashes that stranded
            // recap rows in 'building' left no trace anywhere on the Desktop.
            if result.exitCode != 0 {
                CLILog.failure(
                    args: spec.arguments, exitCode: result.exitCode, stderr: result.stderr
                )
            } else {
                CLILog.warning(args: spec.arguments, stderr: result.stderr)
            }
            await MainActor.run {
                self.isBuilding = false
                self.stopPolling()
                self.error = Self.failureMessage(
                    result, label: spec.failureLabel, parseEnvelope: spec.parseEnvelope
                )
                if self.error == nil { onSuccess() }
                // Authoritative load once the CLI has finished writing.
                Task {
                    await self.reload()
                    await self.onRecapsChanged?()
                }
            }
        }
    }

    /// Records 👍/👎 on one topic, plus an optional comment.
    ///
    /// A comment makes `catchup feedback` run the learning interpreter and, on a
    /// presentation correction, a whole-recap regen — a strong-tier compose the
    /// CLI performs SYNCHRONOUSLY, so this can take minutes and can insert a new
    /// recap row. It therefore takes the same lifecycle as a build rather than
    /// running unattended. Its output is plain text, not the run envelope, so
    /// nothing is parsed out of stdout.
    ///
    /// `onSuccess` runs once the command succeeded, so the comment can stay in
    /// its field until then: sending the same one again finishes it.
    func submitFeedback(topicIndex: Int, rating: Int, comment: String, onSuccess: @escaping @MainActor () -> Void) {
        guard let recap = selected else { return }
        run(Self.feedbackRun(
            recapID: recap.id, topicIndex: topicIndex, rating: rating, comment: comment
        ), onSuccess: onSuccess)
    }

    /// `catchup run` exits non-zero only on a Go-level error (an invalid window,
    /// a failed insert). A recap that was *composed* and failed exits 0 with
    /// `"status":"failed"` in the envelope, so with `parseEnvelope` the JSON is
    /// inspected too — otherwise a failed recap would report as a clean build.
    /// Internal rather than private so the envelope rules are testable without
    /// spawning the CLI.
    nonisolated static func failureMessage(
        _ result: (exitCode: Int32, stdout: String, stderr: String),
        label: String,
        parseEnvelope: Bool = true
    ) -> String? {
        if result.exitCode != 0 {
            let failure = CLIRunnerError.nonZeroExit(code: result.exitCode, stderr: result.stderr)
            if let reason = failure.localWaitReason { return reason }
            return result.stderr.isEmpty
                ? "\(label) (exit \(result.exitCode))"
                : String(result.stderr.prefix(300))
        }
        guard parseEnvelope,
              let data = result.stdout.data(using: .utf8),
              let envelope = try? JSONDecoder().decode(RunEnvelope.self, from: data),
              envelope.status == "failed" else {
            return nil
        }
        return envelope.error.isEmpty ? label : String(envelope.error.prefix(300))
    }

    /// The two fields of `catchup run --json`'s envelope (`cmd/catchup.go`'s
    /// `catchupRunEnvelope`) the UI reacts to. Both decode tolerantly so a future
    /// envelope field, or an omitted one, never turns a readable run into a
    /// decode failure.
    private struct RunEnvelope: Decodable {
        let status: String
        let error: String

        enum CodingKeys: String, CodingKey {
            case status, error
        }

        init(from decoder: Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            status = try container.decodeIfPresent(String.self, forKey: .status) ?? ""
            error = try container.decodeIfPresent(String.self, forKey: .error) ?? ""
        }
    }

    // MARK: - Acknowledge

    /// "I'm caught up": marks the selected recap's whole window read across the
    /// five `read_at` surfaces and stamps `acknowledged_at` (CATCHUP-01), then
    /// reloads so the button flips to its label and the auto-window caption moves.
    /// Go marks the window read and stamps the recap in one write; the list
    /// re-reads after the answer (Go's write is another process's), and a
    /// refusal stays on the recap's row with Retry.
    func acknowledge() async {
        guard let recap = selected else { return }
        let id = recap.id
        let _: ActResult? = await presses.send(.catchupAcknowledge, row: Self.row(id), label: TowerPressText.marking) {
            ScreenIDRequest(requestID: $0, id: Int64(id))
        }
    }

    /// The row key of recap `id`'s acknowledge.
    static func row(_ id: Int) -> String { "recap:\(id)" }

    // MARK: - Inline source detail

    // Read-only fetches backing the document's expandable source rows, one per
    // ref area the Go gather emits (internal/db/catchup.go). They read the VM's
    // own live `dbPool` — the same handle the recap list streams from — so a
    // source cited by a recap always resolves against current data. nil means the
    // row is gone (pruned, deleted) OR that reading it failed; the card renders
    // both as "no longer available", but a failure is logged rather than
    // swallowed, so a broken pool is not indistinguishable from a pruned row.

    /// Runs one source resolution, logging a thrown error before falling back to
    /// nil. `label` names the row, so the log line identifies which ref failed.
    private func resolve<T>(_ label: String, _ read: (Database) throws -> T?) -> T? {
        do {
            return try dbPool.read(read)
        } catch {
            print("CatchUp: \(label) read failed: \(error)")
            return nil
        }
    }

    func digest(byID id: Int) -> Digest? {
        resolve("digest \(id)") { try DigestQueries.fetchByID($0, id: id) }
    }

    func track(byID id: Int) -> Track? {
        resolve("track \(id)") { try TrackQueries.fetchByID($0, id: id) }
    }

    func streamDigest(byID id: Int) -> StreamDigest? {
        resolve("stream digest \(id)") { try StreamDigestQueries.fetchByID($0, id: id) }
    }

    func meetingRecap(byID id: Int) -> MeetingRecap? {
        resolve("meeting recap \(id)") { try MeetingRecapQueries.fetchByID($0, id: id) }
    }

    func transcript(byID id: Int) -> MeetingTranscript? {
        resolve("transcript \(id)") { try MeetingTranscriptQueries.fetch($0, id: Int64(id)) }
    }

    /// A decision ref resolves to its ledger row plus its mention trail — the
    /// mentions are what make a one-line decision checkable.
    func decision(byID id: Int) -> (idea: Idea, mentions: [IdeaMention])? {
        resolve("decision \(id)") { db -> (idea: Idea, mentions: [IdeaMention])? in
            guard let idea = try IdeaQueries.fetchOne(db, id: id) else { return nil }
            return (idea, try IdeaQueries.fetchMentions(db, ideaID: id))
        }
    }

    func inboxItem(byID id: Int) -> InboxItem? {
        resolve("inbox item \(id)") { try InboxQueries.fetchByID($0, id: id) }
    }

    func target(byID id: Int) -> Target? {
        resolve("target \(id)") { try TargetQueries.fetchByID($0, id: id) }
    }

    /// "from Ann in #eng" for an inbox source — the same caption the Go gather
    /// builds (`ListCatchupInbox`'s `Meta`). Resolved here because the row
    /// itself carries only namespaced Slack ids, which would read as noise.
    /// Empty when neither side resolves.
    func inboxOrigin(_ item: InboxItem) -> String {
        guard let names = resolve("inbox origin for item \(item.id)", { db -> (sender: String, channel: String)? in
            // fetchByID, not fetchDisplayName: the latter falls back to the raw
            // id, and "from 1:U0A9" is worse than no attribution at all.
            let sender = try UserQueries.fetchByID(db, id: item.senderUserID)?.bestName ?? ""
            let channel = try ChannelQueries.fetchByID(db, id: item.channelID)?.name ?? ""
            return (sender, channel)
        }) else {
            return ""
        }

        // An accumulated channel item (#586) names everyone who wrote, not
        // only the newest sender.
        let sender = item.isAccumulated
            ? item.mentionSendersLabel(names: inboxMentionSenders(item))
            : names.sender
        return Self.originCaption(sender: sender, channel: names.channel)
    }

    /// "from Ann in #eng"; either half dropped when empty.
    nonisolated static func originCaption(sender: String, channel: String) -> String {
        var parts: [String] = []
        if !sender.isEmpty { parts.append("from \(sender)") }
        if !channel.isEmpty { parts.append("in #\(channel)") }
        return parts.joined(separator: " ")
    }

    /// Display names of the senders an accumulated channel item lists (#586),
    /// keyed by namespaced user id; an unresolved sender is simply absent.
    func inboxMentionSenders(_ item: InboxItem) -> [String: String] {
        guard item.isAccumulated else { return [:] }
        let names = resolve("inbox mention senders for item \(item.id)") { db -> [String: String]? in
            var names: [String: String] = [:]
            for id in Set(item.mentionList.map(\.sender)) {
                if let name = try UserQueries.fetchByID(db, id: id)?.bestName, !name.isEmpty {
                    names[id] = name
                }
            }
            return names
        }
        return names ?? [:]
    }

    /// Message deep link for an inbox source: the item's stored permalink when
    /// present, else an archives link built from channel + message ts. Channel
    /// ids are namespaced "<accountID>:C…" since migration 00048; Slack wants the
    /// bare id. Static so the URL rules are testable without a view or DB.
    nonisolated static func slackMessageURL(for item: InboxItem) -> URL? {
        if !item.permalink.isEmpty { return URL(string: item.permalink) }
        return SlackDeepLink.archives(channelID: item.channelID, messageTS: item.messageTS)
    }

    /// The same rule for one message of an accumulated channel item (#586).
    nonisolated static func slackMessageURL(for mention: InboxItem.Mention, channelID: String) -> URL? {
        if let permalink = mention.permalink, !permalink.isEmpty { return URL(string: permalink) }
        return SlackDeepLink.archives(channelID: channelID, messageTS: mention.ts)
    }

    // MARK: - CLI (drains stdout+stderr concurrently, off the concurrency pool)

    nonisolated private static func runCLI(
        path: String, arguments: [String]
    ) async -> (exitCode: Int32, stdout: String, stderr: String) {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: path)
        process.arguments = arguments
        // Every CLIRun follows the owner's Run, Regenerate or rating.
        process.environment = CLIOrigin.owner.environment(await Constants.resolvedEnvironmentAsync())
        process.currentDirectoryURL = Constants.processWorkingDirectory()
        return await ProcessPipes.run(process).trimmed
    }
}
