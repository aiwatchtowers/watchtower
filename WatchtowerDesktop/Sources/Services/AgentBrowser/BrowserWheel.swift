import Foundation
import Observation

/// Who uses one browser: the agent or the owner. What the agent does to the page
/// waits while the owner has it; looking at the page does not.
///
/// All that writes `holder` runs on the main actor and takes effect at once, so the
/// last one wins:
/// - to the owner: `ownerInput` (a press in the page, or back, forward, reload and
///   the address in the panel) and `takeOver`;
/// - to the agent: `giveBack`, `returnTime` without input of the owner's, and a
///   new grant or the end of a sign-in, which call `giveBack`.
///
/// An input that comes before the time is up starts it over. A closed wheel stays as
/// it is and lets nobody act.
///
/// Two things of a connect run keep the wheel with the owner against all of these:
/// `isSealed`, until the seal goes, and `isRetired`, for good.
@MainActor
@Observable
final class BrowserWheel {
    enum Holder: Sendable { case agent, owner }

    private(set) var holder = Holder.agent

    /// The owner is signing in for the agent, which waits for that too, whoever holds
    /// the wheel.
    var signinOpen = false {
        didSet {
            if signinOpen != oldValue { countIdle() }
            update()
        }
    }

    /// The owner does a step only he can do: nothing gives the wheel back.
    var isSealed = false {
        didSet { update() }
    }

    /// The run of this browser is over: no agent is left to give the wheel to. The owner's
    /// Give back means that he is done with the browser.
    var isRetired = false {
        didSet { update() }
    }

    /// How long after the owner's last input the wheel goes back by itself.
    static let returnTime: Duration = .seconds(120)
    /// How long a sign-in waits for the owner's next input, when `onSigninIdle` is there.
    static let signinIdleTime: Duration = .seconds(900)

    /// Whether the page is of a site outside the grant: from there only the owner gives
    /// the wheel back.
    @ObservationIgnored var isOnForeignPage: () -> Bool = { false }
    /// The owner pressed something, whoever held the wheel before.
    @ObservationIgnored var onInput: (Date) -> Void = { _ in }
    /// The wheel changed hands. What these do is done before anyone who waits goes on.
    @ObservationIgnored var onTake: () -> Void = {}
    @ObservationIgnored var onReturn: () -> Void = {}
    /// The owner is done with a retired browser: he gave it back or closed it.
    @ObservationIgnored var onRetiredReturn: () -> Void = {}
    /// The owner left an open sign-in alone for `signinIdleTime`; nil lets it wait on.
    @ObservationIgnored var onSigninIdle: (() -> Void)?

    private let clock: any Clock<Duration>
    @ObservationIgnored private var timer: Task<Void, Never>?
    @ObservationIgnored private var idle: Task<Void, Never>?
    @ObservationIgnored private var waiting: [(id: UUID, answer: CheckedContinuation<Bool, Never>)] = []
    @ObservationIgnored private var isClosed = false

    init(clock: any Clock<Duration> = ContinuousClock()) { self.clock = clock }

    /// Whether the agent may act now.
    var isFree: Bool { !isClosed && holder == .agent && !signinOpen && !isSealed && !isRetired }

    // MARK: - Changing hands

    func ownerInput(at date: Date) {
        guard !isClosed else { return }
        onInput(date)
        takeOver()
    }

    /// The owner's button, which is no press in the page.
    func takeOver() {
        hold()
        countIdle()
    }

    /// The owner gets the wheel without a move of his, so an open sign-in's time runs on.
    func hold() {
        guard !isClosed else { return }
        timer?.cancel()
        timer = nil
        if holder == .agent {
            holder = .owner
            onTake()
        }
        update()
    }

    func giveBack() {
        guard !isClosed, !isSealed, holder == .owner else { return }
        guard !isRetired else { return onRetiredReturn() }
        holder = .agent
        onReturn()
        update()
    }

    /// The owner closes a retired browser. A seal does not stop him: the wheel goes to nobody.
    func discard() {
        guard !isClosed, isRetired else { return }
        onRetiredReturn()
    }

    /// Another page is shown.
    func pageChanged() { update() }

    /// The browser closed: nobody waits any more.
    func close() {
        isClosed = true
        countIdle()
        update()
        stopWaiting()
    }

    // MARK: - The agent waits

    /// True once the agent may act; false after `timeout`, when the caller is
    /// cancelled and when the browser closes. Without time it answers at once.
    func waitForAgent(timeout: Duration) async -> Bool {
        if isFree { return true }
        guard !isClosed, timeout > .zero else { return false }
        let id = UUID()
        let timer = Task { [weak self, clock] in
            guard (try? await clock.sleep(for: timeout)) != nil else { return }
            self?.answer { $0 == id }
        }
        defer { timer.cancel() }
        return await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                if isFree || isClosed || Task.isCancelled {
                    continuation.resume(returning: isFree && !Task.isCancelled)
                } else {
                    waiting.append((id, continuation))
                }
            }
        } onCancel: {
            Task { @MainActor in self.answer { $0 == id } }
        }
    }

    /// Everyone who waits is told how things are now.
    func stopWaiting() { answer { _ in true } }

    /// How many wait.
    var waitingCount: Int { waiting.count }

    private func answer(_ isMeant: (UUID) -> Bool) {
        let isFree = isFree
        let meant = waiting.filter { isMeant($0.id) }
        waiting.removeAll { isMeant($0.id) }
        meant.forEach { $0.answer.resume(returning: isFree) }
    }

    // MARK: - The time

    /// Starts or stops the time to the return as things are now, and lets those who
    /// wait go on when they may. A time that runs goes on.
    private func update() {
        if isFree { answer { _ in true } }
        guard mayReturn else {
            timer?.cancel()
            timer = nil
            return
        }
        guard timer == nil else { return }
        timer = Task { [weak self, clock] in
            guard (try? await clock.sleep(for: Self.returnTime)) != nil, !Task.isCancelled, let self else { return }
            timer = nil
            if mayReturn { giveBack() }
        }
    }

    private var mayReturn: Bool {
        !isClosed && !isSealed && !isRetired && holder == .owner && !signinOpen && !isOnForeignPage()
    }

    /// Starts the time of an open sign-in over, or stops it when none is open.
    private func countIdle() {
        idle?.cancel()
        idle = nil
        guard signinOpen, !isClosed, onSigninIdle != nil else { return }
        idle = Task { [weak self, clock] in
            guard (try? await clock.sleep(for: Self.signinIdleTime)) != nil, !Task.isCancelled else { return }
            self?.onSigninIdle?()
        }
    }
}
