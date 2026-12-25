import UIKit

/// iOS's auto-lock switch; a test puts its own in place.
@MainActor
protocol IdleTimerControlling: AnyObject {
    var isIdleTimerDisabled: Bool { get set }
}

extension UIApplication: IdleTimerControlling {}
