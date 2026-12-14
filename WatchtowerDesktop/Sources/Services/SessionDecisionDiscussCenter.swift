import Foundation
import GRDB
import Observation
import WatchtowerCore

/// The Discuss chats on session decisions (board #2640), app-wide: the
/// chat itself lives in the embedded chat center by its key, so leaving a
/// list or its place never stops a reply; this keeps each shown chat's
/// key and a failed open's error, by decision id. Which decision a
/// list shows the chat of is the list's own (`SessionDecisionsViewModel.discussing`).
///
/// Modelled on the ask "Not clear?" chat (`OwnerAsksViewModel.openExplain`):
/// an open reads the decision again (a merge may have moved it to another
/// workbench), finds or creates its conversation, then starts the hidden
/// first turn when the chat holds nothing; a stored partial or failed reply
/// offers Retry instead, unless the owner stopped it.
@MainActor
@Observable
final class SessionDecisionDiscussCenter {
    /// The app's embedded chats, set only where a CLI can run the assistant
    /// (AppState); nil: Discuss shows disabled.
    @ObservationIgnored var chats: EmbeddedChatCenter?
    @ObservationIgnored var chatWrites: ChatWrites = .notReady
    /// The sessions waiting in the Undo window of a session delete
    /// (PROJ-17): their folder is never read.
    @ObservationIgnored var hiddenSessions: @MainActor () -> Set<Int64> = { [] }
    /// Seams for tests: the provider and capability rows a turn's folder
    /// access follows.
    @ObservationIgnored var configProvider: @MainActor () -> String? = { ConfigService().aiProvider }
    @ObservationIgnored var catalog: AIModelCatalog = .shared

    /// Why a decision's chat could not be opened; cleared by its next open.
    private(set) var errors: [Int64: String] = [:]
    /// Failed opens Retry cannot mend (the decision is gone with its
    /// workbench): their failure shows without Retry.
    private(set) var final: Set<Int64> = []
    /// Each shown chat's key by decision id, once its conversation is
    /// known: only the key, so the surface (its prompt holds the ask, up to
    /// a whole review document) lives no longer than its engine. Dropped by
    /// `close`.
    private var keys: [Int64: EmbeddedChatKey] = [:]
    /// How many panes show each decision's chat (`retain` / `close`): the
    /// Decisions page covers a still-mounted session report, so two can.
    @ObservationIgnored private var panes: [Int64: Int] = [:]
    /// Bumped as an engine is made: what `engine(for:)` observes.
    private var builds: [Int64: Int] = [:]

    private let dbPool: DatabasePool
    private let defaults: UserDefaults

    init(dbPool: DatabasePool, defaults: UserDefaults = .standard) {
        self.dbPool = dbPool
        self.defaults = defaults
    }

    var isAvailable: Bool { chats != nil }

    /// Opens the chat of decision `id`; its pane calls it from `.task`, so
    /// leaving the pane (Back) cancels an open still finding the
    /// conversation: it then makes no engine and starts no turn.
    func open(_ id: Int64) async {
        guard chats != nil else { return }
        errors[id] = nil
        final.remove(id)
        let spec: ChatSurfaceSpec
        do {
            spec = try await makeSpec(id)
        } catch {
            guard !Task.isCancelled else { return }
            NSLog("SessionDecisionDiscussCenter: opening the chat of decision %lld: %@", id, error.localizedDescription)
            errors[id] = error.localizedDescription
            if error is DecisionGone {
                keys[id] = nil
                final.insert(id)
            }
            return
        }
        guard !Task.isCancelled, let engine = ensureEngine(spec, id: id) else { return }
        if !engine.startFirstTurnIfEmpty(hidden: SessionDecisionDiscussPrompt.firstTurn) {
            // The history may have been read only now (its first read failed).
            offerRetry(engine)
        }
    }

    /// A pane showing decision `id`'s chat appeared; `close` when it goes.
    func retain(_ id: Int64) {
        panes[id, default: 0] += 1
    }

    /// A pane of the chat left the screen (Back, or its place went). Once
    /// the last one is gone its key and error are forgotten; the engine,
    /// and a turn it runs, stay in the chat center by key until the next
    /// open finds them again.
    func close(_ id: Int64) {
        let left = (panes[id] ?? 0) - 1
        if left > 0 {
            panes[id] = left
            return
        }
        panes[id] = nil
        keys[id] = nil
        errors[id] = nil
        final.remove(id)
        builds[id] = nil
    }

    /// Whether a failed open offers Retry: not once the decision is gone.
    func offersRetry(_ id: Int64) -> Bool {
        !final.contains(id)
    }

    /// The decision's chat as the center holds it; nil until an open found
    /// its conversation, or after the center let an idle one go (the next
    /// open makes it again). Only reads: safe in a view's body.
    func engine(for id: Int64) -> EmbeddedChatEngine? {
        _ = builds[id]  // a rebuild shows
        guard let chats, let key = keys[id] else { return nil }
        return chats.loaded(key)
    }

    /// The chat from `spec`. An engine still held under the decision's old
    /// workbench (a merge re-keyed the chat) is moved to the new key, so the
    /// chat never has two engines; a kept engine takes the surface read on
    /// this open, its history stays.
    private func ensureEngine(_ spec: ChatSurfaceSpec, id: Int64) -> EmbeddedChatEngine? {
        guard let chats else { return nil }
        keys[id] = spec.key
        _ = chats.adopt(spec)
        let kept = chats.loaded(spec.key) != nil
        let engine = chats.engine(for: spec)
        engine.onOwnerStop = { [weak self] turnID in self?.recordStop(turnID) }
        if !kept { offerRetry(engine) }
        builds[id, default: 0] += 1
        return engine
    }

    /// The stored reply's Retry, re-sending the hidden first turn, except
    /// for a reply the owner stopped: Stop and quit store the same
    /// `partial` row, so the stop is remembered here.
    private func offerRetry(_ engine: EmbeddedChatEngine) {
        if let last = engine.messages.last, stoppedTurns.contains(last.message.turnID) { return }
        engine.offerRetryOfStoredReply(hiddenPrompt: SessionDecisionDiscussPrompt.firstTurn)
    }

    /// The turns the owner stopped, by turn id (a random UUID), newest last,
    /// kept across launches; the oldest go past `stoppedRepliesLimit`.
    private var stoppedTurns: [String] {
        defaults.stringArray(forKey: Self.stoppedRepliesKey) ?? []
    }

    private func recordStop(_ turnID: String) {
        var ids = stoppedTurns.filter { $0 != turnID }
        ids.append(turnID)
        defaults.set(Array(ids.suffix(Self.stoppedRepliesLimit)), forKey: Self.stoppedRepliesKey)
    }

    static let stoppedRepliesKey = "decisionDiscuss.stoppedTurnIDs"
    static let stoppedRepliesLimit = 200

    /// The decision's surface: the decision as stored now, its workbench
    /// (gone: no conversation is made), folder, ask and target, then the
    /// conversation through `chat.new`. A broken ask row leaves the ask out
    /// of the prompt rather than the chat closed.
    private func makeSpec(_ id: Int64) async throws -> ChatSurfaceSpec {
        let hidden = hiddenSessions()
        let read = try await dbPool.read { db -> (SessionDecision, String?, OwnerAsk?, Target?)? in
            guard let decision = try SessionDecisionQueries.decision(db, id: id),
                  try WorkbenchQueries.fetch(db, id: decision.workbenchID) != nil else { return nil }
            let folder = try SessionDecisionDiscussSurface.readFolder(db, decision: decision, hiddenSessions: hidden)
            var ask: OwnerAsk?
            do {
                ask = try decision.askID.flatMap { try OwnerAskQueries.ask(db, id: $0, projectID: decision.workbenchID) }
            } catch {
                NSLog("SessionDecisionDiscussCenter: reading ask %lld of decision %lld: %@",
                      decision.askID ?? 0, id, error.localizedDescription)
            }
            let target = try decision.targetID.flatMap { try TargetQueries.fetchByID(db, id: Int($0)) }
            return (decision, folder, ask, target)
        }
        guard let (decision, folder, ask, target) = read else { throw DecisionGone() }
        let conversationID = try await conversation(decision)
        return SessionDecisionDiscussSurface.spec(
            decision: decision, ask: ask, target: target.map { (title: $0.text, intent: $0.intent) },
            conversationID: conversationID, folder: folder, configProvider: configProvider, catalog: catalog)
    }

    /// The decision's conversation; a refusal because the workbench went
    /// meanwhile reads as a gone decision. A failed re-read keeps the
    /// original error (logged; Retry stays).
    private func conversation(_ decision: SessionDecision) async throws -> Int64 {
        do {
            return try await SessionDecisionDiscussSurface.conversationID(decision: decision, dbPool: dbPool,
                                                                          writes: chatWrites)
        } catch {
            let gone: Bool
            do {
                gone = try await dbPool.read { try SessionDecisionQueries.decision($0, id: decision.id) == nil }
            } catch let reread {
                NSLog("SessionDecisionDiscussCenter: re-reading decision %lld after a failed chat.new: %@",
                      decision.id, reread.localizedDescription)
                throw error
            }
            if gone { throw DecisionGone() }
            throw error
        }
    }

    private struct DecisionGone: LocalizedError {
        var errorDescription: String? { "This decision no longer exists." }
    }
}

/// A Discuss pane's Retry, tied to the pane: leaving it (Back, or its place
/// going) cancels an open still finding the conversation, so it makes no
/// engine and starts no turn. A turn already started is the engine's and
/// keeps running.
@MainActor
final class SessionDecisionDiscussOpener {
    private(set) var task: Task<Void, Never>?

    func open(_ id: Int64, in center: SessionDecisionDiscussCenter) {
        task?.cancel()
        task = Task { await center.open(id) }
    }

    func cancel() {
        task?.cancel()
        task = nil
    }
}
