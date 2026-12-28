import Foundation

/// A banner of an automation's card: "Needs your confirmation", or what Go
/// says about the recipe's way to main.
package struct CardBanner: Equatable, Sendable {
    package let title: String
    package let text: String
    package let tooltip: String
    package let buttons: [RecipeGitStatus.Button]

    /// The automation is stopped, not only its push.
    package var isConfirmation: Bool { title == RecipeGitPresentation.confirmationTitle }

    package init(title: String, text: String, tooltip: String, buttons: [RecipeGitStatus.Button]) {
        self.title = title
        self.text = text
        self.tooltip = tooltip
        self.buttons = buttons
    }

    package init(_ banner: RecipeGitStatus.Banner) {
        self.init(title: banner.title, text: banner.text, tooltip: banner.tooltip, buttons: banner.buttons)
    }
}

/// Where a recipe's git status is shown. The words are Go's; a recipe
/// without a status (no git, not read, unreadable) shows nothing of it.
package enum RecipeGitPresentation {
    package static let confirmationTitle = "Needs your confirmation"
    package static let deletedLine = "Deleted on this Mac. It no longer runs here."

    /// The part of a status that is still said when the last read failed
    /// (`readFailed`): a refusal or a conflict that waits for the owner, as
    /// its buttons are his only way out, and a deleted recipe. Any other may
    /// be over, so the card and the row are today's.
    package static func shown(_ status: RecipeGitStatus?, readFailed: Bool) -> RecipeGitStatus? {
        guard let status, readFailed, !status.deleted else { return status }
        switch status.state {
        case .refusedHook, .refusedSetup, .refusedRemote, .conflict: return status.banner == nil ? nil : status
        default: return nil
        }
    }

    /// At most two, in screen order: "Needs your confirmation" first, then a
    /// queue banner. A stopped recipe that is not on main yet has one: its
    /// confirmation is what sends it.
    package static func banners(_ automation: Automation, _ status: RecipeGitStatus?) -> [CardBanner] {
        let status = live(status)
        let isStopped = automation.needsConfirmation && automation.parseError.isEmpty && automation.removedAt == nil
        guard isStopped else { return [status?.banner].compactMap { $0.map(CardBanner.init) } }
        let sends = status?.confirmPushes == true
        let branch = status.map(\.mainBranch).flatMap { $0.isEmpty ? nil : $0 } ?? "main"
        let confirmation = CardBanner(
            title: confirmationTitle,
            text: "It won't run until you confirm it." + (sends ? " Then it goes to \(branch)." : ""),
            tooltip: "", buttons: [.review]
        )
        return [confirmation] + (sends ? [] : [status?.banner].compactMap { $0.map(CardBanner.init) })
    }

    /// The caption under the card's schedule.
    package static func cardLine(_ status: RecipeGitStatus?) -> String? {
        nonEmpty(live(status)?.line)
    }

    /// The list row's last line when it waits for the owner; a failed run's
    /// error goes before it.
    package static func rowLine(failedRun: Bool, _ status: RecipeGitStatus?) -> String? {
        failedRun ? nil : nonEmpty(live(status)?.rowLine)
    }

    /// Deleted recipes that wait for the owner's decision, by name.
    package static func deletedRows(_ statuses: [RecipeGitStatus]) -> [RecipeGitStatus] {
        statuses.filter { deletedBanner($0) != nil }.sorted {
            let order = $0.displayName.localizedStandardCompare($1.displayName)
            return order == .orderedSame ? $0.path < $1.path : order == .orderedAscending
        }
    }

    package static func deletedBanner(_ status: RecipeGitStatus) -> CardBanner? {
        status.deleted ? status.banner.map(CardBanner.init) : nil
    }

    /// Confirming the recipe as it is sends a text main does not have, so
    /// the editor's Confirm is on although its hash is confirmed. A queued
    /// state hides from Go's `confirm_pushes` whether the file was edited
    /// since, so a conflict and a refused check count too: that Confirm is
    /// the only way out of an edit made outside the app.
    package static func confirmQueuesText(_ status: RecipeGitStatus?) -> Bool {
        guard let status = live(status) else { return false }
        return status.confirmPushes || (status.op == "write" && [.conflict, .refusedHook].contains(status.state))
    }

    /// A status read after the deletion, while the list still has the
    /// automation, is the deleted recipe's row, not this card's.
    private static func live(_ status: RecipeGitStatus?) -> RecipeGitStatus? {
        status.flatMap { $0.deleted ? nil : $0 }
    }

    private static func nonEmpty(_ text: String?) -> String? {
        text.flatMap { $0.isEmpty ? nil : $0 }
    }
}

extension RecipeGitStatus {
    package var displayName: String { name.isEmpty ? fileStem : name }
}

extension RecipeGitStatus.Button {
    package var title: String {
        switch self {
        case .edit: "Edit"
        case .compare: "Compare…"
        case .review: "Review…"
        case .restore: "Restore"
        case .projectSetup: "Project Setup…"
        case .tryAgain: "Try Again"
        }
    }
}

extension AutomationChangePresentation {
    /// What the approval hash leaves out, with its values: no earlier text
    /// is kept to compare with.
    package static func unhashedLines(_ detail: AutomationDetail) -> [String] {
        var lines = ["Name: \(detail.name)"]
        if !detail.description.isEmpty { lines.append("Description: \(detail.description)") }
        if case let .button(label, _) = RecipeFrontmatter.trigger(kind: detail.triggerKind, specJSON: detail.triggerSpec) {
            lines.append("Button label: \(label)")
        }
        lines.append("Waits for you up to \(detail.pauseTimeoutHours) h")
        return lines
    }
}
