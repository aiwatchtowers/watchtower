import Foundation
import WatchtowerInterface
import WatchtowerSync

/// The shared Inbox copy (`WatchtowerInterface.TowerText`); the phone's own `TowerText` (the tower word) keeps
/// the plain name.
typealias InboxText = WatchtowerInterface.TowerText
/// The generated Inbox card; the phone's `Card` is the card recipe.
typealias InboxCard = WatchtowerInterface.Card

/// The Inbox tab's own strings, the ones only the phone draws (mobile Inbox spec §7). Every other line comes from
/// the shared models and `InboxText`. `InboxPhoneTextTests` pins each one.
enum InboxPhoneText {
    static let tabTitle = "Inbox"
    static let needsApproval = "Needs approval"
    /// An `inbox_act` the outbox could not deliver.
    static func notDelivered(hub: String) -> String {
        "Not delivered — \(TowerText.name(hub)) didn't get it."
    }

    /// A press queued for a hub that lost the always-on workspace's lease before it arrived, and the hub holding it
    /// now could not take (`InboxCenter.reroute`).
    static func queuedPressDropped(hub: String) -> String {
        "A press queued for \(TowerText.name(hub)) wasn't applied — it no longer runs this Inbox. Press it again."
    }

    /// The phone could not read its copy of the Inbox or queue a press (a local failure): Retry tries again.
    static let localFailure = "This iPhone couldn't read or send that. Try again."
    /// A refusal echo without a message.
    static let refusedFallback = "Watchtower refused this action."
    /// A command the phone's transport does not carry.
    static let notOnThePhone = "This isn't available on the phone."
    /// An Inbox press in the Not delivered list: "Done in the Inbox".
    static func inInbox(_ verb: String) -> String {
        "\(verb) in the Inbox"
    }

    static let inboxAction = "An Inbox action"

    /// A Not delivered press's one button, naming what it retries: "Retry Done", "Retry Approve"; "Retry" when the
    /// press has no name (a read mark, a card button).
    static func retryTitle(for request: ActRequest) -> String {
        // A failed proposal's own Retry stays "Retry".
        guard let verb = verb(of: request), verb != InboxText.retry else { return InboxText.retry }
        return retryTitle(label: verb)
    }

    /// A Not delivered card button: "Retry Draft replies".
    static func retryTitle(label: String) -> String {
        "\(InboxText.retry) \(label)"
    }

    /// The root's line while the hub is away: "as of 40 min ago".
    static func asOf(_ phrase: String) -> String {
        "as of \(phrase)"
    }

    /// A reminder's link to the message it is about.
    static let messageLink = "Open the message"
    /// The ⋯ menu's title.
    static let more = "More"

    /// A verb the phone does not send, as its disabled menu entry or button: "Hand to Agent… — on your Mac".
    static func macOnlyLabel(_ label: String, note: String? = InboxText.onYourMac) -> String {
        guard let note, !note.isEmpty else { return label }
        return "\(label) — \(note.prefix(1).lowercased())\(note.dropFirst())"
    }

    /// The row detail's link out: "Open in Slack ↗" from the row's "Open in Slack".
    static func openInDetail(_ openLabel: String) -> String {
        "\(openLabel) ↗"
    }

    /// An automation card's header line (mockup §4): "ϟ Weekly mail roundup · run #12 · 2 h ago", or "ϟ Release
    /// checklist · Updated 12 min ago" on a living card.
    static func cardHeader(automation: String, run: Int64, at: Date, living: Bool, now: Date) -> String {
        if living || run <= 0 {
            return "ϟ \(automation) · \(InboxText.updatedAgo(at, now: now))"
        }
        // runLine is "ϟ run #12 · 2 h ago": the automation goes after its mark.
        return "ϟ \(automation) · \(InboxText.runLine(run: Int(run), at: at, now: now).dropFirst(2))"
    }

    /// The Didn't confirm card's title (mockup §6): the Run Now that may or may not have run.
    static func runNowTitle(_ name: String) -> String {
        "Run “\(name)” now"
    }

    // The approval card (mobile Inbox spec §12.5). Retry and Dismiss without the `permissions` grant are
    // `ChatText.retryElsewhere` / `dismissElsewhere` (the Mac or the tower).
    static let retrying = "Retrying…"
    static let dismissing = "Dismissing…"

    /// An approval press queued while the hub is away.
    static func waitingToSendLine(hub: String) -> String {
        "Waiting to send — it applies when \(TowerText.name(hub)) wakes."
    }

    /// An approval press on its way: "Approving…", "Rejecting…", "Retrying…", "Dismissing…".
    static func busyLine(for request: ActRequest) -> String? {
        guard request.verb == .approval else { return InboxText.busyLabel(for: request) }
        switch request.params.approvalVerb {
        case .approve?: return InboxText.approving
        case .reject?: return InboxText.rejecting
        case .retry?: return retrying
        case .dismiss?: return dismissing
        default: return nil
        }
    }

    /// The outbox's Inbox line while presses wait (mockup §6 Mac away).
    static func waitingToSend(_ count: Int) -> String {
        "Waiting to send · \(count)"
    }

    /// What waits ("Done · Approve") and when it applies.
    static func appliesWhenAwake(verbs: [String], hub: String) -> String {
        let when = "They apply when \(TowerText.name(hub)) wakes."
        return verbs.isEmpty ? when : "\(verbs.joined(separator: " · ")). \(when)"
    }

    static func notDeliveredCount(_ count: Int) -> String {
        "Not delivered · \(count)"
    }

    /// A queued `inbox_act`'s verb as the outbox line names it; nil for a read mark or a press.
    static func verb(of params: [String: JSONValue]) -> String? {
        guard let data = try? JSONEncoder().encode(params), let request = try? JSONDecoder().decode(ActRequest.self, from: data) else {
            return nil
        }
        return verb(of: request)
    }

    /// A press's verb as the screens name it ("Done", "Approve"); nil for a read mark or a card button.
    static func verb(of request: ActRequest) -> String? {
        switch request.verb {
        case .done: return InboxText.done
        case .dismiss: return InboxText.dismiss
        case .runNow: return InboxText.runNow
        case .replyPropose: return InboxText.reply
        case .ref:
            guard let verb = request.params.refVerb else { return nil }
            let title = InboxRefVerbs.title(verb, kind: request.params.refKind ?? .inboxItem)
            return title.isEmpty ? nil : title
        case .approval:
            switch request.params.approvalVerb {
            case .approve?: return InboxText.approve
            case .reject?: return InboxText.reject
            case .retry?: return InboxText.retry
            case .dismiss?: return InboxText.dismiss
            default: return nil
            }
        default: return nil
        }
    }

    /// The list's filter menu (mockup final.html §5): "All ▾", "Release acme 2.0 ▾".
    static func filterMenuLabel(_ title: String) -> String {
        "\(title) ▾"
    }

    /// A card's thread fold (P3a): "▸ 3 more threads", "▸ 1 more thread"; ▾ while open.
    static func threadFold(_ count: Int, isFolded: Bool) -> String {
        "\(isFolded ? "▸" : "▾") \(count) \(count == 1 ? "more thread" : "more threads")"
    }

    /// The Older fold under All (Home switches §8): "▸ Older than 7 days · 234"; ▾ while open.
    static func olderFold(_ count: Int, isOpen: Bool) -> String {
        "\(isOpen ? "▾" : "▸") Older than 7 days · \(count)"
    }

    /// The folded group's line (quiet start spec §1.4): "▸ Folded by your rules · 11" from the shared label; ▾ while
    /// open, the Older fold's arrow.
    static func foldedFold(_ label: String, isOpen: Bool) -> String {
        "\(isOpen ? "▾" : "▸") \(label)"
    }

    /// The setup line's second line while the Inbox is not set up (quiet start spec §1.8, mockup screen 8); its title
    /// is `InboxMacText.setupTitle`.
    static let setupText = "Tell it what matters to you, and it shows here too."

    /// The Earlier header's fold: "▸ 9"; ▾ while open.
    static func earlierFold(_ count: Int, isFolded: Bool) -> String {
        "\(isFolded ? "▸" : "▾") \(count)"
    }

    /// A recipe's approval from an older tower, which names no proposal the phone could decide.
    static func decideAfterUpdate(_ host: TowerHost) -> String {
        "\(ChatText.updateTitle(host)) to decide here"
    }

    /// A filter's waiting number as VoiceOver reads it: "4 waiting".
    static func waitingCount(_ n: Int) -> String {
        "\(n) waiting"
    }

    /// A filter that lists nothing (Needs approval or Waiting for me with nothing in them).
    static let filterEmpty = "Nothing here right now."

    /// A list row's snooze swipe (mockup final.html §5): its default snooze, an hour for a reminder, else a day.
    static let later = "Later"
    /// A list row's read swipe.
    static let markAsRead = "Mark as Read"
    /// The brief screen's History header.
    static let historyHeader = "History"
    /// A past brief day whose record the hub deleted while it was open.
    static let nothingForThisDay = "Nothing for this day."

    /// A target's due date in the short brief's details: "Due December 9", with the year when it is not this one; nil
    /// without a date.
    static func briefDue(_ date: String, now: Date, timeZone: TimeZone) -> String? {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = timeZone
        let thisYear = date.hasPrefix("\(calendar.component(.year, from: now))-")
        return InboxBriefHistory.text(date, thisYear ? "MMMM d" : "MMMM d, yyyy").map { "Due \($0)" }
    }

    /// A short brief line's button as VoiceOver reads it: "Open, Finish the budget draft".
    static func briefButton(_ title: String, line: String) -> String {
        "\(title), \(line)"
    }

    /// A fold's state as VoiceOver reads it.
    static func foldState(isOpen: Bool) -> String {
        isOpen ? "Expanded" : "Collapsed"
    }
}

/// How long a snooze lasts (the Mac's `InboxMessagePane.snoozeChoices`, the reminder's hour) and its `until`.
enum InboxSnooze: CaseIterable {
    case hour, day, threeDays, week

    var label: String {
        switch self {
        case .hour: InboxText.snoozeOneHour
        case .day: InboxText.snoozeOneDay
        case .threeDays: InboxText.snoozeThreeDays
        case .week: InboxText.snoozeOneWeek
        }
    }

    var seconds: TimeInterval {
        switch self {
        case .hour: 3_600
        case .day: 86_400
        case .threeDays: 3 * 86_400
        case .week: 7 * 86_400
        }
    }

    /// The snooze's end, RFC 3339 UTC to the second.
    func until(from now: Date) -> String {
        now.addingTimeInterval(seconds).ISO8601Format()
    }

    /// The menu's choices for an inbox item (the reminder's one hour is its own button).
    static let menu: [Self] = [.day, .threeDays, .week]
}
