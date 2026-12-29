import Foundation
import WatchtowerCore

/// The browser of connect runs without a browser host or a CLI: it writes
/// down every call in order, answers `hosts` and `grant` as scripted, and
/// ends a browser when the test says the owner closed it (`close(run:)`).
package final class FakeConnectBrowserRuns: ConnectBrowserRuns, @unchecked Sendable {
    package enum Event: Equatable, Sendable {
        case hosts(String)
        case register(Int64)
        case grant(Int64)
        case retire(Int64)
        case end(Int64)
        case seal(Int64)
        case unseal(Int64)
    }

    package struct Refused: Error {
        package init() {}
    }

    private struct State {
        var events: [Event] = []
        var tokens: [Int64: String] = [:]
        var agents: [Int64: String] = [:]
        var grantTokens: [Int64: String] = [:]
        var handlers: [Int64: @MainActor () -> Void] = [:]
        var hostAnswers: [Result<ConnectStartInfo, any Error>] = []
        var grantAnswers: [Result<ConnectGrantOutcome, any Error>] = []
        var holdsHosts = false
        var holdsGrants = false
        var endsOnCancel = true
        var heldHosts: [CheckedContinuation<ConnectStartInfo, any Error>] = []
        var heldGrants: [CheckedContinuation<ConnectGrantOutcome, any Error>] = []
        var cancelledHosts = 0
        var cancelledGrants = 0
    }

    private let lock = NSLock()
    private var state = State()
    /// Runs inside the main-actor calls, after each was written down: a host
    /// may end the browser before the session's own call returned.
    @MainActor package var during: ((Event) -> Void)?
    /// What `hosts` answers when nothing is scripted.
    package static let startInfo = ConnectStartInfo(hosts: ["api.slack.com", "app.slack.com"], chrome: true)

    package init() {}

    // MARK: - What happened

    package var events: [Event] { lock.withLock { state.events } }
    /// The numbers registered, oldest first.
    package var registered: [Int64] {
        events.compactMap { if case .register(let run) = $0 { run } else { nil } }
    }
    package var hostsAsked: Int {
        events.filter { if case .hosts = $0 { true } else { false } }.count
    }
    package var cancelledHosts: Int { lock.withLock { state.cancelledHosts } }
    package var cancelledGrants: Int { lock.withLock { state.cancelledGrants } }
    package var isHoldingHosts: Bool { lock.withLock { !state.heldHosts.isEmpty } }
    package var isHoldingGrant: Bool { lock.withLock { !state.heldGrants.isEmpty } }
    package func token(registered run: Int64) -> String? { lock.withLock { state.tokens[run] } }
    package func agent(registered run: Int64) -> String? { lock.withLock { state.agents[run] } }
    package func token(granted run: Int64) -> String? { lock.withLock { state.grantTokens[run] } }

    // MARK: - The script

    /// The next answers of `hosts`, before the default one.
    package func answerHosts(_ answers: Result<ConnectStartInfo, any Error>...) {
        lock.withLock { state.hostAnswers += answers }
    }

    /// The next answers of `grant`, before the default one (granted, logins taken).
    package func answerGrants(_ answers: Result<ConnectGrantOutcome, any Error>...) {
        lock.withLock { state.grantAnswers += answers }
    }

    /// `hosts` calls wait for `releaseHosts`, or for their cancellation.
    package func holdHosts() { lock.withLock { state.holdsHosts = true } }

    /// `grant` calls wait for `releaseGrants`; with `endsOnCancel` false a
    /// cancelled one waits on, as a process that ends late.
    package func holdGrants(endsOnCancel: Bool = true) {
        lock.withLock {
            state.holdsGrants = true
            state.endsOnCancel = endsOnCancel
        }
    }

    /// Later `grant` calls answer at once; the ones held now wait on.
    package func passNewGrants() { lock.withLock { state.holdsGrants = false } }

    package func releaseHosts(_ answer: Result<ConnectStartInfo, any Error>) {
        let held = lock.withLock {
            state.holdsHosts = false
            defer { state.heldHosts = [] }
            return state.heldHosts
        }
        held.forEach { $0.resume(with: answer) }
    }

    package func releaseGrants(_ answer: Result<ConnectGrantOutcome, any Error>) {
        let held = lock.withLock {
            state.holdsGrants = false
            defer { state.heldGrants = [] }
            return state.heldGrants
        }
        held.forEach { $0.resume(with: answer) }
    }

    /// The browser of `run` ends without the session: the owner closed it, or it crashed.
    @MainActor
    package func close(run: Int64) {
        lock.withLock { state.handlers[run] }?()
    }

    // MARK: - ConnectBrowserRuns

    @MainActor package func register(run: Int64, token: String, agent: String) {
        lock.withLock {
            state.events.append(.register(run))
            state.tokens[run] = token
            state.agents[run] = agent
        }
    }

    @MainActor package func retire(run: Int64) { noteOnMain(.retire(run)) }
    /// The handler goes first, as in the app's adapter: our own end is not reported back.
    @MainActor
    package func end(run: Int64) {
        lock.withLock { state.handlers[run] = nil }
        noteOnMain(.end(run))
    }

    @MainActor package func seal(run: Int64) { noteOnMain(.seal(run)) }
    @MainActor package func unseal(run: Int64) { noteOnMain(.unseal(run)) }

    @MainActor
    private func noteOnMain(_ event: Event) {
        note(event)
        during?(event)
    }

    @MainActor package func onEnded(run: Int64, _ handler: @escaping @MainActor () -> Void) {
        lock.withLock { state.handlers[run] = handler }
    }

    package func hosts(service: String) async throws -> ConnectStartInfo {
        note(.hosts(service))
        guard lock.withLock({ state.holdsHosts }) else {
            return try lock.withLock { state.hostAnswers.isEmpty ? .success(Self.startInfo) : state.hostAnswers.removeFirst() }.get()
        }
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { held in
                lock.withLock { state.heldHosts.append(held) }
                if Task.isCancelled { releaseHosts(.failure(CancellationError())) }  // cancelled before it was held
            }
        } onCancel: {
            lock.withLock { state.cancelledHosts += 1 }
            releaseHosts(.failure(CancellationError()))
        }
    }

    package func grant(run: Int64, token: String, service: String) async throws -> ConnectGrantOutcome {
        lock.withLock {
            state.events.append(.grant(run))
            state.grantTokens[run] = token
        }
        guard lock.withLock({ state.holdsGrants }) else {
            let answer = lock.withLock {
                state.grantAnswers.isEmpty ? .success(ConnectGrantOutcome(chromeFailed: false)) : state.grantAnswers.removeFirst()
            }
            return try answer.get()
        }
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { held in
                let ends = lock.withLock {
                    state.heldGrants.append(held)
                    return state.endsOnCancel
                }
                if ends, Task.isCancelled { releaseGrants(.failure(CancellationError())) }
            }
        } onCancel: {
            let ends = lock.withLock {
                state.cancelledGrants += 1
                return state.endsOnCancel
            }
            if ends { releaseGrants(.failure(CancellationError())) }
        }
    }

    private func note(_ event: Event) {
        lock.withLock { state.events.append(event) }
    }
}
