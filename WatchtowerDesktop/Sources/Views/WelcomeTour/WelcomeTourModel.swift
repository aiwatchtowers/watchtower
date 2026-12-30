import Foundation
import Observation
import os
import WatchtowerCore

private let welcomeTourModelLog = Logger(subsystem: Constants.bundleID, category: "welcome-tour")

/// The tour screen's state: whether the map is up, the toolbar's mode, and
/// whether the page asked to close. The page has `readyTimeout` (10 s,
/// `readyDeadline`) to post `ready`; past it, or on any `error` (a script
/// error, a load that could not start, the web content process ending after
/// ready), the screen shows
/// the native fallback for the rest of its life — a late or repeated
/// `ready` never brings the map back.
@MainActor
@Observable
final class WelcomeTourModel {
    enum Phase: Equatable {
        case loading, ready, failed
    }

    private(set) var phase: Phase = .loading
    /// The toolbar's mode: set by the segmented control, or by the page
    /// when it switches itself (`.mode`, never echoed back to the page).
    var mode: WelcomeTourMode = .explore
    /// The page's Escape or the fallback's: the screen closes the tour.
    private(set) var closeRequested = false

    @ObservationIgnored private let clock: any Clock<Duration>
    @ObservationIgnored private let readyTimeout: Duration
    /// The ready deadline; visible to tests, which await its last step.
    @ObservationIgnored private(set) var timeout: Task<Void, Never>?
    /// When the deadline was armed, for the timeout's log line.
    @ObservationIgnored private var startedAt: ContinuousClock.Instant?

    /// How long the page has to post `ready`. A cold WebKit start after a
    /// restart, with the app busy at launch, missed 3 s (ask #1269).
    static let readyDeadline: Duration = .seconds(10)

    init(clock: any Clock<Duration> = ContinuousClock(), readyTimeout: Duration = WelcomeTourModel.readyDeadline) {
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
            guard phase == .loading else { return nil }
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

    /// The deadline passed without `ready`: the fallback, for good.
    private func timedOut() {
        guard phase == .loading else { return }
        let elapsed = startedAt.map { String(describing: $0.duration(to: .now)) } ?? "unknown"
        welcomeTourModelLog.error("Welcome tour page not ready after \(elapsed, privacy: .public); showing the fallback")
        fail()
    }

    private func fail() {
        phase = .failed
        timeout?.cancel()
    }
}
