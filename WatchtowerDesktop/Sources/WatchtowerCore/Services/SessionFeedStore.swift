import Foundation
import os

/// Holds the chat feed of one session and merges each poll of
/// `watchtower workbench session-feed` into it: upsert by entry id keeping the
/// first position, so a growing agent message updates in place. The subagent
/// markers are kept apart in `subagents` (the 👥 list's source, #2065), upserted
/// the same way, so a subagent whose status changed updates in place there.
/// The first read is a tail read (the last `tailSize` entries); earlier
/// entries come a page at a time from `loadEarlierPage()` (#2065 Task 8).
@MainActor
package final class SessionFeedStore: ObservableObject {
    /// Entries per tail read and per earlier page.
    package static let tailSize = 60

    @Published package private(set) var entries: [SessionFeedEntry] = []
    /// Entries before the first one held exist and can be read a page at a
    /// time (`loadEarlierPage()`). False once the first page is held, and
    /// when the CLI refuses the page's `before` id for good.
    @Published package private(set) var hasEarlierPage = false
    /// The last earlier-page read failed (kept apart from a poll's `error`,
    /// which an `--after` read clears). Until `retryEarlierPage()` the page
    /// is not asked for again, so a layout pass never respawns the CLI. The
    /// reader's own ask (`askEarlierPage`) releases a failure nobody was told of.
    @Published package private(set) var earlierPageError: String?
    /// False while only the feed's reading place asked for that page (`askEarlierPage`): the pane shows no error then,
    /// and the reader's own ask at the top reads the page again.
    @Published package private(set) var tellsEarlierPageError = true
    /// Every subagent marker read so far, from the feed's `subagents` list and
    /// the `subagent` entries; never part of `entries` by the list.
    @Published package private(set) var subagents: [SessionFeedEntry] = []
    /// A read has succeeded once; a later failure never resets it.
    @Published package private(set) var feedLoaded = false
    @Published package private(set) var error: String?
    /// The agent's open tool call from the last good read (an empty read
    /// included); the live line shows it, it is never an entry.
    @Published package private(set) var activity: SessionFeedActivity?

    @Published package private(set) var live: SessionFeedLive?
    @Published package private(set) var liveError: String?
    @Published package private(set) var liveLoaded = false
    /// Each Claude Code conversation's transcript directory, as the CLI read it (`transcript_dirs`): Open output on
    /// an agent-finished row reads an agent's output only from that project.
    @Published package private(set) var transcriptDirs: [String: String] = [:]
    private var liveGeneration = 0
    /// Only the selected child: preserve expected resume across Retry or a
    /// foreground task restart without starting any additional observer.
    private var subagentObservation: (key: SubagentObservationKey, value: SessionSubagentObservation)?
    private var subagentObservationGeneration = 0

    /// No CLI binary was found: the pane shows the error and never polls.
    package let runnerMissing: Bool
    /// Every read of the pane goes through it, so a read already in flight
    /// is joined instead of spawning a second CLI.
    package private(set) lazy var poller = SessionFeedPoller { [weak self] in await self?.refresh() }

    private let sessionID: Int64
    private let runner: CLIRunnerProtocol
    private var cursor = ""
    /// The id of the first entry held from the tail pages: `--before` for
    /// the next earlier page.
    private var before = ""
    /// An earlier page is being read; another ask is a no-op meanwhile.
    package private(set) var loadingEarlierPage = false
    /// The panes' asks for earlier pages that have not ended, those whose read has not started included.
    private var earlierPageAsks = 0
    /// Tests: each ask as it comes, quiet or not.
    package var earlierPageAskProbe: ((_ quietly: Bool) -> Void)?
    /// An earlier page is held: a later tail read (cursor still empty) must
    /// not move `before` back to the tail.
    private var heldEarlierPage = false
    private var index: [String: Int] = [:]
    private var subagentIndex: [String: Int] = [:]
    private var screenGate = ForegroundRefreshGate()
    /// The open-time trace of the pane showing this store. The store starts
    /// one as it is made (before the pane renders its first feed), so every
    /// mark of the open lands on it; `refresh()` marks the CLI phases.
    package private(set) var openTrace: WorkchatOpenTrace?
    /// The last CLI read started; the next one waits for it, so the pane
    /// never runs two CLI processes at once (main feed and subagent alike).
    private var lastRead: Task<Void, Never>?

    /// `runner` nil: the CLI binary is missing (`runnerMissing`).
    package init(sessionID: Int64, runner: CLIRunnerProtocol?) {
        self.sessionID = sessionID
        self.runner = runner ?? UnavailableRunner()
        runnerMissing = runner == nil
        beginOpenTrace(reopen: false)
    }

    /// Starts the trace of one pane open and marks `.appear`. Called once
    /// per open (the store's init, `WorkbenchesViewModel.feedStore`), so a
    /// kept store shown again (`reopen: true`) always times its own open: a
    /// trace a pane left unpainted is abandoned (its interval ends), never
    /// carried into the next open.
    package func beginOpenTrace(reopen: Bool) {
        openTrace?.abandon()
        let trace = WorkchatOpenTrace(sessionID: sessionID, reopen: reopen)
        openTrace = trace
        trace.mark(.appear)
    }

    /// The pane's poll: one read now, then while `isActive` one more every
    /// `interval`. A read due while `isOnScreen` is false (the main window
    /// hidden, minimised or covered) is skipped, and `screenChanged` reads at
    /// once on the way back. Returns when inactive or cancelled.
    package func follow(
        interval: Duration = .seconds(3),
        isActive: () -> Bool,
        isOnScreen: () -> Bool
    ) async {
        guard !runnerMissing else { return }
        if gatedTick(isOnScreen()) { await poller.refresh() }
        while isActive() {
            try? await Task.sleep(for: interval)
            if Task.isCancelled { return }
            if gatedTick(isOnScreen()) { await poller.refresh() }
        }
    }

    /// The app's windows went on or off screen (`UIVisibilityCenter`): back
    /// on screen after a skipped read, the feed is read now.
    package func screenChanged(_ onScreen: Bool) async {
        guard !runnerMissing, screenGate.setOnScreen(onScreen) else { return }
        await poller.refresh()
    }

    private func gatedTick(_ onScreen: Bool) -> Bool {
        _ = screenGate.setOnScreen(onScreen)
        return screenGate.tick()
    }

    /// Reads what is new since the last cursor (a tail read of the last
    /// `tailSize` entries while none exists). A failure keeps the entries and
    /// sets `error`.
    package func refresh() async {
        let tailRead = cursor.isEmpty
        var args = ["workbench", "session-feed", "--session", String(sessionID), "--json"]
        args += tailRead ? ["--tail", String(Self.tailSize)] : ["--after", cursor]
        let generation = liveGeneration
        // The open this read started for: a newer pane's trace begun while it
        // runs is not marked by it.
        let trace = openTrace
        do {
            trace?.mark(.spawn)
            let data = try await read(args)
            trace?.mark(.exit)
            let payload = try Self.decode(data)
            trace?.mark(.decode)
            for conversation in payload.replaced { replace(conversation, with: payload.entries) }
            merge(payload.entries.filter { !payload.replaced.contains($0.conversation) || $0.kind == "separator" })
            mergeSubagents(payload.entries.filter { $0.kind == "subagent" } + payload.subagents)
            mergeTranscriptDirs(payload.transcriptDirs)
            // Only a tail read prints `before`; an `--after` read leaves it.
            if tailRead, !heldEarlierPage { setBefore(payload.before) }
            cursor = payload.cursor
            feedLoaded = true
            if generation == liveGeneration {
                activity = payload.activity
                liveLoaded = true
                if payload.liveOK == true, let snapshot = payload.live {
                    live = snapshot
                    liveError = nil
                } else {
                    liveError = payload.liveError ?? WorkchatLivePresentation.unavailable
                }
            }
            error = nil
        } catch {
            self.error = error.localizedDescription
            if generation == liveGeneration {
                liveLoaded = true
                liveError = WorkchatLivePresentation.unavailable
            }
        }
    }

    /// Reads the page of `tailSize` entries before the first one held and
    /// puts it in front; returns how many dialog entries
    /// (`WorkchatFeedAdapter.dialog`) this page added, never counting what a
    /// poll appended meanwhile. A no-op (0) without an
    /// earlier page, while one is being read, or after a failed one (until
    /// `retryEarlierPage()`, or the reader's `askEarlierPage` when nobody was
    /// told of it). Goes through the pane's serial read, so it never
    /// overlaps a poll. A failure keeps the entries and sets
    /// `earlierPageError`; the page stays asked for (`hasEarlierPage`), except
    /// when the CLI refuses its `before` id for good, which ends the paging
    /// quietly (logged, no `earlierPageError`).
    @discardableResult
    package func loadEarlierPage() async -> Int {
        guard hasEarlierPage, earlierPageError == nil, !before.isEmpty, !loadingEarlierPage, !runnerMissing else {
            return 0
        }
        loadingEarlierPage = true
        defer { loadingEarlierPage = false }
        while true {
            let asked = before
            let added = await readEarlierPage(before: asked)
            // A poll replaced the conversation meanwhile and `before` moved: the page before the new one is read.
            guard added == nil, hasEarlierPage else { return added ?? 0 }
        }
    }

    /// One read of the page before `asked`; nil when `before` moved while it waited.
    private func readEarlierPage(before asked: String) async -> Int? {
        do {
            let data = try await read([
                "workbench", "session-feed", "--session", String(sessionID), "--json",
                "--tail", String(Self.tailSize), "--before", asked
            ])
            guard asked == before else { return nil }
            let payload = try Self.decode(data)
            let added = prepend(payload.entries)
            mergeSubagents(payload.entries.filter { $0.kind == "subagent" } + payload.subagents)
            mergeTranscriptDirs(payload.transcriptDirs)
            heldEarlierPage = true
            setBefore(payload.before)
            return WorkchatFeedAdapter.dialog(added).count
        } catch {
            guard asked == before else { return nil }
            if Self.refusesBefore(error) {
                // The same id fails every time: paging ends quietly (no
                // error with a Retry that could never succeed).
                Self.log.notice("session \(self.sessionID, privacy: .public): earlier pages end, before refused")
                setBefore("")
            } else {
                earlierPageError = error.localizedDescription
            }
            return 0
        }
    }

    /// A pane asks for earlier pages, before its read of them starts; `earlierPageAskEnded()` follows each ask.
    /// `quietly`: its feed's reading place asks, not the reader. The panes of a session share this store, so a quiet
    /// ask makes a failure untold only when no other ask is on its way and no failure is held. The reader's ask makes
    /// it told at any time, and an untold failure from before goes with it: that page is read again.
    package func askEarlierPage(quietly: Bool) {
        earlierPageAskProbe?(quietly)
        if !quietly {
            if !tellsEarlierPageError {
                // First the error, so the pane never shows the old one.
                earlierPageError = nil
                tellsEarlierPageError = true
            }
        } else if earlierPageAsks == 0, earlierPageError == nil, tellsEarlierPageError {
            tellsEarlierPageError = false
        }
        earlierPageAsks += 1
    }

    /// The pane's batch of earlier pages ended, or it joined the one it already runs.
    package func earlierPageAskEnded() {
        earlierPageAsks -= 1
    }

    /// The owner's Retry after a failed earlier page: reads it again.
    @discardableResult
    package func retryEarlierPage() async -> Int {
        earlierPageError = nil
        return await loadEarlierPage()
    }

    private static let log = Logger(subsystem: "com.watchtower.desktop", category: "SessionFeed")

    /// The CLI's `--before` errors that the same id gives on every try
    /// (`internal/sessionfeed/feed.go` `TailPage`): an id no longer in the
    /// feed, or a legacy Codex id ("L<offset>") repeated across conversations.
    /// Each text is pinned in `internal/sessionfeed/feed_tail_test.go`:
    /// "is ambiguous" by `TestTailPage_AmbiguousBeforeIsAnError`, "no such
    /// entry" by `TestTailPage_UnknownBeforeIsAnError`.
    private static func refusesBefore(_ error: Error) -> Bool {
        guard case let CLIRunnerError.nonZeroExit(_, stderr) = error else { return false }
        return stderr.contains("is ambiguous") || stderr.contains("no such entry")
    }

    private func setBefore(_ id: String) {
        before = id
        hasEarlierPage = !id.isEmpty
    }

    /// The session left working: the old step must not flash on the next turn.
    package func clearActivity() {
        liveGeneration += 1
        subagentObservation = nil
        subagentObservationGeneration += 1
        activity = nil; live = nil; liveError = nil; liveLoaded = false
    }

    /// One serial loop for the open pane. While the root stays active,
    /// completed child history pauses but its immediate parent is observed
    /// for resume. No per-agent timer or tree walk is started.
    package func followSubagent(
        _ toolUseID: String,
        interval: Duration = .seconds(3),
        readsMainFeed: Bool = false,
        parentToolUseID: String? = nil,
        isSessionActive: (() -> Bool)? = nil,
        isRunning: () -> Bool,
        isOnScreen: () -> Bool,
        onEntries: ([SessionFeedEntry]) -> Void,
        onActivity: (SessionFeedActivity?) -> Void = { _ in },
        onLive: (SessionFeedLive?, String?) -> Void = { _, _ in },
        onStatus: (String) -> Void = { _ in },
        onError: (String?) -> Void = { _ in }
    ) async {
        guard !runnerMissing else { return }
        if isSessionActive != nil { subagentObservationGeneration += 1 }
        let generation = subagentObservationGeneration
        func isCurrentObservation() -> Bool { isSessionActive == nil || generation == subagentObservationGeneration }
        let observationKey = SubagentObservationKey(child: toolUseID, parent: parentToolUseID)
        if isSessionActive != nil, subagentObservation?.key != observationKey {
            subagentObservation = (observationKey, SessionSubagentObservation())
        }
        var observation = isSessionActive != nil ? (subagentObservation?.value ?? SessionSubagentObservation()) : SessionSubagentObservation()
        func rememberObservation() {
            if isSessionActive != nil, isCurrentObservation(), subagentObservation?.key == observationKey {
                subagentObservation = (observationKey, observation)
            }
        }
        func readChild() async {
            do {
                let result = try await subagentFeed(toolUseID)
                guard !Task.isCancelled, isCurrentObservation() else { return }
                if isSessionActive != nil {
                    let status = observation.receiveOwn(snapshot: result.live, entries: result.entries,
                                                        error: result.liveError, now: .now)
                    rememberObservation()
                    onStatus(status)
                    // A fresh read clock does not make the previous run's
                    // completed transcript an acknowledgement of resume.
                    if observation.awaitingOwnEvidence, result.liveError == nil { onError(nil); return }
                }
                onEntries(result.entries); onActivity(result.activity)
                onLive(result.live, result.liveError); onError(nil)
            } catch {
                guard !Task.isCancelled, isCurrentObservation() else { return }
                if isSessionActive != nil {
                    let status = observation.receiveOwn(snapshot: nil, entries: [], error: error.localizedDescription, now: .now)
                    rememberObservation()
                    onStatus(status)
                }
                onError(error.localizedDescription); onLive(nil, WorkchatLivePresentation.unavailable)
            }
        }
        func readParent() async -> SessionFeedLive? {
            if isSessionActive != nil, let parentToolUseID {
                // Only the immediate parent, never a tree-wide fan-out.
                do {
                    let result = try await subagentFeed(parentToolUseID)
                    guard !Task.isCancelled, isCurrentObservation() else { return nil }
                    onError(result.liveError)
                    return result.liveError == nil ? result.live : nil
                } catch {
                    guard !Task.isCancelled, isCurrentObservation() else { return nil }
                    onError(error.localizedDescription)
                }
            } else if readsMainFeed || isSessionActive != nil {
                await poller.refresh()
                return liveError == nil ? live : nil
            }
            return nil
        }
        var opening = true
        func tick() async {
            guard isOnScreen(), !Task.isCancelled, isCurrentObservation() else { return }
            let readOwn = opening || isSessionActive == nil || observation.shouldReadOwn
            opening = false
            if readOwn { await readChild() }
            guard !Task.isCancelled, isOnScreen(), isCurrentObservation() else { return }
            if let isSessionActive, !isSessionActive() { return }
            let parent = await readParent()
            guard !Task.isCancelled, isOnScreen(), isCurrentObservation() else { return }
            if let isSessionActive, !isSessionActive() { return }
            if isSessionActive != nil {
                let resumed = observation.receiveParent(parent, childID: toolUseID, now: .now)
                rememberObservation()
                if let status = observation.parentTransition { onStatus(status) }
                if resumed { await readChild() }
            }
        }
        await tick()
        while isCurrentObservation() && (isSessionActive?() ?? isRunning()) {
            try? await Task.sleep(for: interval)
            if Task.isCancelled { return }
            await tick()
        }
    }

    /// The feed of one subagent run with its own open tool call; not merged
    /// into the main feed.
    package func subagentFeed(
        _ toolUseID: String
    ) async throws -> (entries: [SessionFeedEntry], activity: SessionFeedActivity?, live: SessionFeedLive?, liveError: String?) {
        let data = try await read([
            "workbench", "session-feed", "--session", String(sessionID), "--subagent", toolUseID, "--json"
        ])
        let payload = try Self.decode(data)
        return (payload.entries.filter { SessionFeedEntry.knownKinds.contains($0.kind) }, payload.activity,
                payload.liveOK == true ? payload.live : nil,
                payload.liveOK == true ? nil : (payload.liveError ?? WorkchatLivePresentation.unavailable))
    }

    /// Runs one CLI read after the one before it has finished. The read
    /// lives in its own task, so a cancelled caller never overlaps the next;
    /// a closed pane's in-flight read also runs to completion (one process
    /// at a time, never killed).
    private func read(_ args: [String]) async throws -> Data {
        let previous = lastRead
        let runner = runner
        let task = Task { @MainActor () throws -> Data in
            await previous?.value
            return try await runner.run(args: args)
        }
        lastRead = Task { _ = try? await task.value }
        return try await task.value
    }

    private static func decode(_ data: Data) throws -> SessionFeedPayload {
        try JSONDecoder().decode(SessionFeedPayload.self, from: data)
    }

    /// A read's directories win; a conversation it no longer lists keeps the one read before.
    private func mergeTranscriptDirs(_ dirs: [String: String]) {
        guard !dirs.isEmpty else { return }
        let merged = transcriptDirs.merging(dirs) { _, new in new }
        if merged != transcriptDirs { transcriptDirs = merged }
    }

    private func merge(_ incoming: [SessionFeedEntry]) {
        for entry in incoming where SessionFeedEntry.knownKinds.contains(entry.kind) {
            if let i = index[entry.id] {
                entries[i] = entry
            } else {
                index[entry.id] = entries.count
                entries.append(entry)
            }
        }
    }

    /// The conversation as the CLI rebuilt it (`replaced`): its entries take the place of the ones held, in transcript
    /// order; the separator and the other conversations stay. While an earlier page exists that starts inside it, the
    /// entries before the first one held stay behind that page, which then ends at the new first one.
    private func replace(_ conversation: String, with incoming: [SessionFeedEntry]) {
        func isOwn(_ entry: SessionFeedEntry) -> Bool { entry.conversation == conversation && entry.kind != "separator" }
        var seen = Set(entries.filter { !isOwn($0) }.map(\.id))
        var fresh = incoming.filter {
            isOwn($0) && SessionFeedEntry.knownKinds.contains($0.kind) && seen.insert($0.id).inserted
        }
        let held = entries.filter(isOwn)
        let startsInside = hasEarlierPage && entries.first.map(isOwn) == true
        if startsInside {
            let ids = Set(fresh.map(\.id))
            if let first = held.first(where: { ids.contains($0.id) }), let cut = fresh.firstIndex(where: { $0.id == first.id }) {
                fresh.removeFirst(cut)
            } else {
                fresh.removeFirst(max(0, fresh.count - max(Self.tailSize, held.count)))
            }
        }
        let slot = entries.firstIndex(where: isOwn)
            ?? entries.lastIndex { $0.conversation == conversation }.map { $0 + 1 } ?? entries.count
        var merged = entries
        merged.removeAll(where: isOwn)
        merged.insert(contentsOf: fresh, at: slot)
        if merged != entries {
            entries = merged
            index = Dictionary(merged.enumerated().map { ($1.id, $0) }) { first, _ in first }
        }
        if startsInside, let first = fresh.first { setBefore(first.id) }
    }

    /// An earlier page goes in front; an entry already held stays where it
    /// is, and an id repeated inside the page (legacy Codex "L<offset>") is
    /// taken once, the first time. Returns the entries added.
    private func prepend(_ page: [SessionFeedEntry]) -> [SessionFeedEntry] {
        var seen = Set(index.keys)
        let fresh = page.filter { SessionFeedEntry.knownKinds.contains($0.kind) && seen.insert($0.id).inserted }
        guard !fresh.isEmpty else { return [] }
        entries = fresh + entries
        index = Dictionary(entries.enumerated().map { ($1.id, $0) }) { first, _ in first }
        return fresh
    }

    private func mergeSubagents(_ incoming: [SessionFeedEntry]) {
        for entry in incoming where entry.kind == "subagent" {
            if let i = subagentIndex[entry.id] {
                // The first known start time stays: an `--after` read dates a
                // marker by its meta.json mtime, and Done's order must not jump.
                var entry = entry
                if let first = subagents[i].subagent?.startedAt { entry.subagent?.startedAt = first }
                subagents[i] = entry
            } else {
                subagentIndex[entry.id] = subagents.count
                subagents.append(entry)
            }
        }
    }
}

/// Stand-in when the CLI binary is missing: the store never polls then, so
/// this is never called.
private struct UnavailableRunner: CLIRunnerProtocol {
    func run(args: [String]) async throws -> Data { Data() }
    func runModel(args: [String], origin: CLIOrigin, timeout: TimeInterval?, stdin: Data?) async throws -> Data { Data() }
}

private struct SubagentObservationKey: Equatable {
    let child: String
    let parent: String?
}
