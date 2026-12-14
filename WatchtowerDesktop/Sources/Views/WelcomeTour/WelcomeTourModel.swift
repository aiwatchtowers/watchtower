import Foundation
import Observation
import os
import WatchtowerCore

private let welcomeTourModelLog = Logger(subsystem: Constants.bundleID, category: "welcome-tour")

/// The tour screen's state: whether the map is up, the toolbar's mode, and
/// whether the page asked to close. The page has `readyTimeout` to post
/// `ready`; past it the screen shows the native fallback while the page goes
/// on loading behind it, and a late `ready` still brings the map (a cold
/// launch after a reboot can take the page past the deadline). An `error`
/// (a script error, a load that could not start, the web content process
/// ending) shows the fallback for the rest of the screen's life — no later
/// `ready` brings the map back.
@MainActor
@Observable
final class WelcomeTourModel {
    enum Phase: Equatable {
        /// The page loads; nothing shows but a spinner.
        case loading
        /// The page missed the ready deadline: the fallback shows, the page
        /// still loads behind it.
        case slow
        case ready
        /// The page cannot show: the fallback for good.
        case failed
    }

    private(set) var phase: Phase = .loading
    /// The native fallback is up: the page missed its deadline or failed.
    var showsFallback: Bool { phase == .slow || phase == .failed }
    /// The toolbar's mode: set by the segmented control, or by the page
    /// when it switches itself (`.mode`, never echoed back to the page).
    var mode: WelcomeTourMode = .explore
    /// The page's Escape or the fallback's: the screen closes the tour.
    private(set) var closeRequested = false

    @ObservationIgnored private let clock: any Clock<Duration>
    @ObservationIgnored private let readyTimeout: Duration
    /// The ready deadline; visible to tests, which await its last step.
    @ObservationIgnored private(set) var timeout: Task<Void, Never>?
    /// When the deadline was armed, for the logs' elapsed times.
    @ObservationIgnored private var startedAt: ContinuousClock.Instant?

    init(clock: any Clock<Duration> = ContinuousClock(), readyTimeout: Duration = .seconds(3)) {
        self.clock = clock
        self.readyTimeout = readyTimeout
    }

    /// Arms the ready deadline once, while the page loads. The deadline
    /// holds the model weakly: a screen closed before it ends leaves a
    /// sleeper that wakes to nothing.
    func start() {
        guard phase == .loading, timeout == nil else { return }
        let clock = clock
        let readyTimeout = readyTimeout
        startedAt = .now
        timeout = Task { [weak self] in
            do {
                try await clock.sleep(for: readyTimeout)
            } catch {
                return // cancelled: the page answered first
            }
            self?.timedOut()
        }
    }

    /// Applies a page message; returns the module id of an **Open**.
    @discardableResult
    func handle(_ message: WelcomeTourMessage) -> String? {
        switch message {
        case .ready:
            guard phase == .loading || phase == .slow else { return nil }
            if phase == .slow {
                welcomeTourModelLog.notice("Welcome tour page ready after the deadline, \(self.elapsed, privacy: .public)")
            }
            phase = .ready
            timeout?.cancel()
        case let .open(module):
            return module
        case .close:
            requestClose()
        case let .mode(mode):
            self.mode = mode
        case .error:
            fail()
        }
        return nil
    }

    /// Esc in the toolbar or the fallback.
    func requestClose() {
        closeRequested = true
    }

    /// The deadline passed without `ready`: the fallback, the page still
    /// loading behind it.
    private func timedOut() {
        guard phase == .loading else { return }
        welcomeTourModelLog.error(
            "Welcome tour page not ready after \(self.elapsed, privacy: .public); the fallback shows while it loads"
        )
        phase = .slow
    }

    private func fail() {
        phase = .failed
        timeout?.cancel()
    }

    /// Time since `start`, for the logs.
    private var elapsed: String {
        guard let startedAt else { return "not started" }
        return String(describing: startedAt.duration(to: .now))
    }
}
