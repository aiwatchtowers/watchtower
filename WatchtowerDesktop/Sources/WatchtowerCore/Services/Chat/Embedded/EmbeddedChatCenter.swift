import Foundation
import Observation

/// App-wide home of the embedded chats' engines (one per `EmbeddedChatKey`),
/// held on `AppState` so a turn keeps streaming after its screen closes or
/// its section collapses (review-rules "Lifecycle & state"). Views fetch the
/// engine here and report when they show or hide it.
///
/// An engine is released when it is idle and no view has shown it for
/// `idleTTL` (5 minutes by default), when its context is deleted (`dropContext`), or explicitly
/// (`release` — onboarding and the setup sheets on close). A busy engine is
/// never released by the sweep, nor one holding follow-ups for a later turn, or
/// files, quotes or text in its field.
@MainActor
@Observable
package final class EmbeddedChatCenter {
    package typealias EngineFactory = (ChatSurfaceSpec, EmbeddedStreamGate) -> EmbeddedChatEngine

    package let gate: EmbeddedStreamGate
    @ObservationIgnored private var engines: [EmbeddedChatKey: EmbeddedChatEngine] = [:]
    /// Keys a view currently shows, with how many views show each.
    @ObservationIgnored private var shownCount: [EmbeddedChatKey: Int] = [:]
    @ObservationIgnored private var hiddenSince: [EmbeddedChatKey: Date] = [:]
    /// Engines let go of while their writes were still under way (board
    /// #670), until those landed: the quit waits for them too.
    @ObservationIgnored private var draining: [ObjectIdentifier: EmbeddedChatEngine] = [:]
    @ObservationIgnored private let makeEngine: EngineFactory
    @ObservationIgnored private let clock: () -> Date
    private let idleTTL: TimeInterval
    /// Clears the unsent text of a deleted chat no engine holds (after a relaunch none does).
    @ObservationIgnored private let draftMirror: EmbeddedDraftMirror?

    package init(
        gate: EmbeddedStreamGate? = nil,
        idleTTL: TimeInterval = 300,
        clock: @escaping () -> Date = Date.init,
        draftMirror: EmbeddedDraftMirror? = nil,
        makeEngine: @escaping EngineFactory
    ) {
        self.gate = gate ?? EmbeddedStreamGate()
        self.idleTTL = idleTTL
        self.clock = clock
        self.draftMirror = draftMirror
        self.makeEngine = makeEngine
    }

    package var count: Int { engines.count }

    /// The engine for `spec.key`, created on first use; the same instance
    /// afterwards, carrying the latest spec (its closures see the surface's
    /// current state).
    package func engine(for spec: ChatSurfaceSpec) -> EmbeddedChatEngine {
        if let existing = engines[spec.key] {
            existing.update(spec: spec)
            return existing
        }
        let engine = makeEngine(spec, gate)
        engines[spec.key] = engine
        hiddenSince[spec.key] = clock()
        return engine
    }

    package func loaded(_ key: EmbeddedChatKey) -> EmbeddedChatEngine? { engines[key] }

    /// The engines held for the contexts of `type` whose id starts with `prefix`, shown or not. Makes none.
    package func loaded(type: String, idPrefix prefix: String) -> [EmbeddedChatEngine] {
        engines.filter { $0.key.contextType == type && $0.key.contextID.hasPrefix(prefix) }.map(\.value)
    }

    /// The engine of `spec`'s conversation still held under another context
    /// id of the same type — its context id changed under it (a workbench
    /// merge re-keyed the conversation) — moved to `spec.key`, running turn
    /// and all, so one conversation never has two engines. nil when
    /// `spec.key` already has one or none is held. Opt-in: only a surface
    /// whose context id can change calls it (the "Not clear?" chat).
    package func adopt(_ spec: ChatSurfaceSpec) -> EmbeddedChatEngine? {
        guard engines[spec.key] == nil, let conversationID = spec.key.conversationID,
              let old = engines.keys.first(where: {
                  $0.contextType == spec.key.contextType && $0.conversationID == conversationID
              }),
              let engine = engines.removeValue(forKey: old) else { return nil }
        engine.rekey(spec: spec)
        engines[spec.key] = engine
        // A view still showing the old key hands its mark over on its own
        // (`embeddedChatVisibility`); until one shows the new key it is idle.
        shownCount[old] = nil
        hiddenSince[old] = nil
        hiddenSince[spec.key] = clock()
        return engine
    }

    package func markShown(_ key: EmbeddedChatKey) {
        shownCount[key, default: 0] += 1
        hiddenSince[key] = nil
    }

    package func markHidden(_ key: EmbeddedChatKey) {
        let remaining = max(0, (shownCount[key] ?? 0) - 1)
        shownCount[key] = remaining == 0 ? nil : remaining
        // A key with no engine (moved by `adopt`, or released) keeps no clock.
        if remaining == 0 { hiddenSince[key] = engines[key] == nil ? nil : clock() }
    }

    /// Releases idle engines no view has shown for `idleTTL`.
    package func sweep(now: Date? = nil) {
        let now = now ?? clock()
        for (key, engine) in engines where shownCount[key] == nil && !engine.hasPendingWork && !engine.hasUnsentInput {
            guard let since = hiddenSince[key], now.timeIntervalSince(since) >= idleTTL else { continue }
            remove(key, quietly: false)
        }
    }

    /// The target/track/idea/recording was deleted, or the recording turned
    /// private: its engines stop without a word and its unsent texts go. Writes
    /// into a conversation deleted with it fail as "not found", which a quiet
    /// shutdown only logs.
    package func dropContext(type: String, id: String) {
        for key in engines.keys where key.contextType == type && key.contextID == id {
            remove(key, quietly: true)
        }
        draftMirror?.clearContext(type: type, id: id)
    }

    /// One deleted conversation (a code question) stops without a word;
    /// other conversations of its context keep their engines.
    package func drop(_ key: EmbeddedChatKey) {
        // An engine clears its own text as it goes.
        if engines[key] == nil { draftMirror?.clear(for: key) }
        remove(key, quietly: true)
    }

    /// A sheet or window that owns its chat closed. Precondition: the key is not opened again while a turn of this
    /// engine is starting. If that turn is then refused, its text goes to the mirror, which the new engine has already
    /// read, and its next write replaces it. No surface does that today.
    package func release(_ key: EmbeddedChatKey) {
        remove(key, quietly: false)
    }

    /// Lets go of `key`'s engine once it is idle: a running or queued turn
    /// ends by itself first (never cut short) and its writes land, then the
    /// engine is dropped. A saved draft's chat moves to the automation's key
    /// only after this, so one conversation never has two engines (spec
    /// 2026-10-24 §4). Returns that engine: what it did not send is in its
    /// composer only, for `carryWords`.
    @discardableResult
    package func releaseWhenIdle(_ key: EmbeddedChatKey) async -> EmbeddedChatEngine? {
        while let engine = engines[key], Self.holdsRelease(engine) {
            await Self.nextChange(of: engine)
        }
        guard let engine = engines[key] else { return nil }
        await engine.finished()
        // Another turn may have started while the writes landed.
        if Self.holdsRelease(engine) {
            return await releaseWhenIdle(key)
        }
        if engines[key] === engine { remove(key, quietly: false) }
        return engine
    }

    /// The unsent words of `released` go to the chat its conversation goes on as, `key`: ahead of what its open engine
    /// holds, else saved for the engine made next. An engine open on another conversation of that context (the move
    /// deleted that empty one) is dropped, its words following. Returns whether one was: its view must ask for the new chat.
    package func carryWords(of released: EmbeddedChatEngine, to key: EmbeddedChatKey) -> Bool {
        var words = [released.takeUnsentWords()]
        let replaced = engines.filter {
            $0.key.contextType == key.contextType && $0.key.contextID == key.contextID && $0.key != key
        }
        for (old, engine) in replaced {
            drop(old)
            words.append(engine.takeUnsentWords())
        }
        if engines[key] == nil, let saved = draftMirror?.restore(for: key) { words.append(saved) }
        let text = words.filter { !$0.isEmpty }.joined(separator: "\n")
        if !text.isEmpty {
            if let open = engines[key] { open.takeIn(text) } else { draftMirror?.save(text, for: key) }
        }
        return !replaced.isEmpty
    }

    /// A turn runs or ends, or messages wait for one: an engine let go of now would lose them.
    private static func holdsRelease(_ engine: EmbeddedChatEngine) -> Bool {
        engine.isBusy || engine.isFinishing || !engine.waiting.isEmpty
    }

    /// Returns at the engine's next change of what `holdsRelease` reads.
    private static func nextChange(of engine: EmbeddedChatEngine) async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            withObservationTracking {
                _ = engine.isBusy
                _ = engine.isFinishing
                _ = engine.waiting
            } onChange: {
                continuation.resume()
            }
        }
    }

    /// App quit: every running reply keeps what streamed, as `partial`. The
    /// queued turns are withdrawn first, so a slot freed here never starts
    /// one — their text comes back as a draft after the restart.
    package func finishAllAsPartial() {
        for engine in engines.values { engine.abandonQueuedForQuit() }
        for engine in engines.values { engine.finishAsPartial() }
    }

    /// The quit's async phase: `finishAllAsPartial`, then waits until every
    /// engine's writes landed (they await the writer, board #670), so a
    /// reply keeps all it streamed.
    package func finishAllAsPartialForQuit() async {
        finishAllAsPartial()
        for engine in Array(engines.values) + Array(draining.values) { await engine.finished() }
    }

    private func remove(_ key: EmbeddedChatKey, quietly: Bool) {
        if let engine = engines[key] {
            engine.shutdown(quietly: quietly)
            let id = ObjectIdentifier(engine)
            draining[id] = engine
            Task { [weak self] in
                await engine.finished()
                self?.draining[id] = nil
            }
        }
        engines[key] = nil
        shownCount[key] = nil
        hiddenSince[key] = nil
    }
}
