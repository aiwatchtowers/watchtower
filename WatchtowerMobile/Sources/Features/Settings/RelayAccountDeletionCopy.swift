import Foundation

/// Delete Relay Account's words (Apple 5.1.1(v), #3349, mockup `relay-account-deletion` D1–D8): the Relay card's row, its
/// confirmation and the card's lines in each state of the deletion. Every text lives here and is asserted in
/// `RelayAccountDeletionCopyTests` and `RelayCardModelTests`.
enum RelayAccountDeletionCopy {
    static let deleteRow = "Delete Relay Account"
    static let deleting = "Deleting…"
    static let title = "Delete your Relay account?"
    static let deleteButton = "Delete Account"
    static let manageSubscription = "Manage Subscription"
    static let tryAgain = "Try Again"
    static let waiting = "Your account will be deleted when Relay is reachable."
    /// The wipe stopped on this iPhone after the relay confirmed the deletion (F2): nothing waits for Relay.
    static let finishingDeleted = "Relay account deleted. Finishing on this iPhone…"
    /// The same stop in a reset's wipe: no relay confirmed a deletion, so the line promises none.
    static let finishingReset = "Finishing on this iPhone…"
    static let notStarted = "Nothing was deleted. Try again."
    static let refused = "Relay didn't confirm the deletion."
    static let deleted = "Relay account deleted."
    static let stillActive = "Your Apple subscription is still active."
    /// The wipe of an identity that never signs again (no call could delete the account), in place of `deleted`. The
    /// relay erases the account's data 7 days after the subscription ends; the account record stays (I2).
    static let reset = "Relay was reset on this iPhone. Its Relay data is erased 7 days after the subscription ends — "
        + "cancel it in Apple's subscriptions."
    /// A Mac's route line after the wipe moved it off the relay (D4), where a lapse says "your subscription ended".
    static let routeDeleted = "your Relay account was deleted"
    /// A Mac's route line after a reset's wipe moved it off the relay (`RelayAccountDeletion.resetReason`): nothing was
    /// deleted, so it never says so (I1).
    static let routeReset = "Relay was reset on this iPhone"

    private static let erases = "Relay erases your account, this iPhone's keys and its push token."
    private static let expires = "Data still waiting for your towers expires within 14 days, backup copies within 35 days."
    private static let notCancelled = "Your Apple subscription is not cancelled — cancel it in Apple's subscriptions."

    /// The confirmation's message (D2): what happens to each Mac. `unlinked`: the Macs on the relay alone; `onICloud`: the
    /// Macs with an iCloud route. An empty list drops its sentence.
    static func message(unlinked: [String], onICloud: [String]) -> String {
        var sentences = [erases]
        if !unlinked.isEmpty {
            sentences.append("\(joined(unlinked)) \(unlinked.count == 1 ? "is" : "are") unlinked from this iPhone.")
        }
        if !onICloud.isEmpty {
            sentences.append("\(joined(onICloud)) \(onICloud.count == 1 ? "stays" : "stay") linked over iCloud.")
        }
        sentences += [expires, notCancelled]
        return sentences.joined(separator: " ")
    }

    /// The Refused line (D5): the told Macs it unlinked, each named; the others are still linked and are not.
    static func refusedLine(unlinked: [String]) -> String {
        ([refused] + unlinked.map { "\($0) was unlinked." }).joined(separator: " ")
    }

    /// The Deleted line (D4, D7): each Mac that was not told, then the Apple subscription while StoreKit reports one.
    /// `reset`: the reset line, which already names the subscription.
    static func deletedLine(untold: [String], subscriptionActive: Bool, reset: Bool = false) -> String {
        var sentences = [reset ? Self.reset : deleted]
        sentences += untold.map { "\($0) wasn't told — remove this iPhone in Watchtower on that Mac." }
        if subscriptionActive, !reset { sentences.append(stillActive) }
        return sentences.joined(separator: " ")
    }

    /// "A", "A and B", "A, B and C".
    static func joined(_ names: [String]) -> String {
        guard let last = names.last else { return "" }
        guard names.count > 1 else { return last }
        return "\(names.dropLast().joined(separator: ", ")) and \(last)"
    }
}
