import WatchtowerInterface

/// What the setup's lists of rules follow: how a new draft meets the rules on
/// the screen (spec 2026-12-30-inbox-setup-mac, D102) and the lines about a
/// list.
enum InboxSetupRules {
    /// Go's `inboxrules.MaxRules`.
    static let limit = 20
    /// Beside the list as it is now, after a save of an older one was refused.
    static let changedLine = "The rules changed meanwhile. Look again."

    /// The draft's rules, then the shown ones that stay beside it: saved
    /// (they have a key), and made from Important or unreadable. A draft's
    /// rule that is on the screen already gives way to the saved one. With
    /// `keepingAll` every saved one stays: the owner has not seen them yet.
    static func merged(draft: [InboxRule], shown: [InboxRule], keepingAll: Bool = false) -> [InboxRule] {
        let saved = shown.filter { !$0.key.isEmpty }
        var result: [InboxRule] = []
        for rule in draft where !result.contains(where: { same($0, rule) }) {
            result.append(saved.first { !$0.unreadable && same($0, rule) } ?? rule)
        }
        let used = Set(result.map(\.key))
        return result + saved.filter { (keepingAll || $0.origin == "guess" || $0.unreadable) && !used.contains($0.key) }
    }

    /// The same action, people, channels, projects and kinds, in any order.
    static func same(_ a: InboxRule, _ b: InboxRule) -> Bool {
        a.action == b.action && Set(a.senders) == Set(b.senders) && Set(a.channels) == Set(b.channels)
            && Set(a.projects) == Set(b.projects) && Set(a.kinds) == Set(b.kinds)
    }

    /// The word before a rule's label.
    static func actionTitle(_ rule: InboxRule) -> String {
        rule.action == "fold" ? "Folded" : "On top"
    }

    /// nil: they fit.
    static func tooManyLine(_ count: Int) -> String? {
        count > limit ? "Up to \(limit) rules. Remove \(count - limit) to go on" : nil
    }

    /// Tune's row. A rule that can't be read does nothing, so it is not counted.
    static func summary(_ rules: [InboxRule]) -> String {
        let working = rules.filter { !$0.unreadable }
        let counts = [("top", "on top"), ("fold", "folded")].compactMap { action, name in
            let count = working.count { $0.action == action }
            return count > 0 ? "\(count) \(name)" : nil
        }
        return counts.isEmpty ? "No rules" : counts.joined(separator: ", ")
    }
}
