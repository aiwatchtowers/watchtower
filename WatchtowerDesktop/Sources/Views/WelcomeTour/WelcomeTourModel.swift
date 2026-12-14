import Foundation
import Observation
import WatchtowerCore

/// The tour screen's state: whether the map is up, the toolbar's mode, and
/// whether the page asked to close. The page has `readyTimeout` to post
/// `ready`; past it, or on any `error` (a script error, a load that could
/// not start, the web content process ending after ready), the screen shows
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
        timeout = Task { [weak self] in
            do {
                try await clock.sleep(for: readyTimeout)
            } catch {
                return // cancelled: the page answered first
            }
            self?.fail()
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

    private func fail() {
        phase = .failed
        timeout?.cancel()
    }
}
