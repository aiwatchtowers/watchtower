import Foundation
import Observation

/// The owner's question before a script of the agent's runs (`eval`, spec §6):
/// Run once or Do not run. One browser has at most one open; it holds no place in
/// the command queue. The first answer wins: the owner's, no answer within
/// `BrowserWire.evalWait`, or a withdrawal (the caller left, the browser closed, a
/// new grant, a sign-in, another host). Only the panel's buttons give an answer
/// of the owner's; no command of the socket does.
@MainActor
@Observable
final class BrowserQuestion: Identifiable {
    enum Answer: Equatable {
        case runOnce
        case doNotRun
        /// Taken back before the owner answered, and why.
        case withdrawn(BrowserWire.Failure)
    }

    /// The longest script the owner is asked about, in Unicode scalars.
    static let scriptLimit = 10_000
    static let cancelled = BrowserWire.Failure(.closed, "the call was cancelled", notRun: true)

    let id = UUID()
    let script: String
    /// The host shown when the question was asked: the script runs only there.
    let host: String
    let grantID: Int64
    /// The first answer; nil while the question is open.
    private(set) var given: Answer?

    @ObservationIgnored private var waiting: [CheckedContinuation<Answer, Never>] = []
    @ObservationIgnored private var timer: Task<Void, Never>?
    @ObservationIgnored private let onAnswer: (BrowserQuestion) -> Void
    /// Whether the owner's time to answer is over, by the question's clock.
    @ObservationIgnored private let isOver: () -> Bool

    /// `clock` counts the owner's time to answer; `onAnswer` hears of the first answer.
    init(
        script: String,
        host: String,
        grantID: Int64,
        clock: any Clock<Duration>,
        onAnswer: @escaping (BrowserQuestion) -> Void = { _ in }
    ) {
        self.script = script
        self.host = host
        self.grantID = grantID
        self.onAnswer = onAnswer
        isOver = Self.over(after: BrowserWire.evalWait, on: clock)
        timer = Task { [weak self, clock] in
            guard (try? await clock.sleep(for: BrowserWire.evalWait)) != nil, !Task.isCancelled else { return }
            self?.give(.doNotRun)
        }
    }

    /// The first answer wins; the later ones do nothing. Run once after the time
    /// is over is no, even before the timer's own wake-up has run.
    func give(_ answer: Answer) {
        guard given == nil else { return }
        let answer = answer == .runOnce && isOver() ? .doNotRun : answer
        given = answer
        timer?.cancel()
        timer = nil
        onAnswer(self)
        let waiting = waiting
        self.waiting = []
        waiting.forEach { $0.resume(returning: answer) }
    }

    private static func over<C: Clock<Duration>>(after wait: Duration, on clock: C) -> () -> Bool {
        let end = clock.now.advanced(by: wait)
        return { clock.now >= end }
    }

    /// The answer once there is one. A cancelled caller withdraws the question.
    func answer() async -> Answer {
        if let given { return given }
        return await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                if Task.isCancelled { give(.withdrawn(Self.cancelled)) }
                if let given {
                    continuation.resume(returning: given)
                } else {
                    waiting.append(continuation)
                }
            }
        } onCancel: {
            Task { @MainActor in self.give(.withdrawn(Self.cancelled)) }
        }
    }
}
