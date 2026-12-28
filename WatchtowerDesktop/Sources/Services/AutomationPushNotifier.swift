import CryptoKit
import Foundation
import OSLog
import WatchtowerCore

private let log = Logger(subsystem: Constants.bundleID, category: "automation-push")

/// Where a click on a "not pushed" notice goes.
enum AutomationPushPlace: String, Sendable {
    /// The recipe's card.
    case card
    /// The compare panel.
    case compare
    /// Project Setup of the recipe's workbench.
    case projectSetup = "project_setup"
}

/// What a click on a "not pushed" notice names.
struct AutomationPushTarget: Equatable, Sendable {
    let place: AutomationPushPlace
    let path: String
    /// 0: the recipe is deleted.
    let automationID: Int64
    let workbenchID: Int64
}

/// Tells the owner once per save and reason when a recipe waits for him alone
/// (spec §6): a retry of the same save that is refused for another reason is
/// news, as Go clears its mark for that.
/// The mark follows the notice, so an app that dies between them tells him
/// again under the same key, never not at all; within one app a mark that
/// failed is repeated without its notice.
@MainActor
final class AutomationPushNotifier {
    struct Notice: Equatable, Sendable {
        /// Names the refusal, its reason included: the phone hears each one.
        let key: String
        /// The Mac banner's place, without the reason: a new reason replaces
        /// the banner that opens the old one's place. One per recipe and
        /// save, and one per folder for what the whole folder is refused.
        let identifier: String
        let body: String
        let place: AutomationPushPlace
        let path: String
        let workbenchID: Int64
        /// 0: the recipe is deleted.
        let automationID: Int64
    }

    typealias Mark = @MainActor (_ path: String, _ generation: Int64) async throws -> Void

    nonisolated static let title = "Automation not pushed"
    nonisolated static let pushType = "automation_push"

    private let send: (Notice) -> Void
    /// What the last notice of this app said about each recipe, marked or not.
    private var told: [String: Refusal] = [:]

    private struct Refusal: Equatable {
        let generation: Int64
        let state: AutomationPushState

        init(_ status: RecipeGitStatus) {
            generation = status.generation
            state = status.state
        }
    }

    init(send: @escaping (Notice) -> Void = NotificationService.shared.sendAutomationNotPushed) {
        self.send = send
    }

    /// `queuedAt`: the queue rows' times by path; the oldest names its
    /// folder's notice.
    func notify(_ statuses: [RecipeGitStatus], queuedAt: [String: String], mark: Mark) async {
        let waiting = statuses.filter(Self.concerns)
        let folderWide = waiting.filter { Self.isFolderWide($0.state) }
        for status in waiting where status.needsNotice && !Self.isFolderWide(status.state) {
            if !isTold(status) {
                let hash = Self.pathHash(status.path)
                tell([status], key: "automation.not_pushed:\(hash):\(status.state.rawValue):\(status.generation)",
                     identifier: "automation.not_pushed:\(hash):\(status.generation)")
            }
            await record([status], mark)
        }
        struct Group: Hashable {
            let folderID: Int64
            let state: AutomationPushState
        }
        let groups = Dictionary(grouping: folderWide) { Group(folderID: $0.folderID, state: $0.state) }
        for (group, all) in groups.sorted(by: { ($0.key.folderID, $0.key.state.rawValue) < ($1.key.folderID, $1.key.state.rawValue) }) {
            let untold = all.filter(\.needsNotice)
                .sorted { (queuedAt[$0.path] ?? "", $0.path) < (queuedAt[$1.path] ?? "", $1.path) }
            guard let oldest = untold.first else { continue }
            // The owner already knows about this folder: its new row is only
            // marked. He does too when a mark of its notice failed.
            if all.allSatisfy({ $0.needsNotice && !isTold($0) }) {
                tell(untold, key: "automation.not_pushed:folder:\(group.folderID):\(group.state.rawValue):"
                    + "\(Self.pathHash(oldest.path)):\(oldest.generation)",
                     identifier: "automation.not_pushed:folder:\(group.folderID)")
            }
            await record(untold, mark)
        }
    }

    private func isTold(_ status: RecipeGitStatus) -> Bool { told[status.path] == Refusal(status) }

    private func tell(_ statuses: [RecipeGitStatus], key: String, identifier: String) {
        for status in statuses { told[status.path] = Refusal(status) }
        guard let first = statuses.first, let place = Self.place(first.state) else { return }
        send(Notice(key: key, identifier: identifier, body: Self.body(statuses), place: place, path: first.path,
                    workbenchID: first.workbenchID, automationID: first.automationID))
    }

    private func record(_ statuses: [RecipeGitStatus], _ mark: Mark) async {
        for status in statuses {
            do {
                try await mark(status.path, status.generation)
            } catch {
                // Repeated after the next status read, or by the next launch.
                log.error("marking a push notice: \(AutomationsViewModel.message(for: error), privacy: .public)")
            }
        }
    }

    /// The recipe waits for the owner alone, told or not.
    nonisolated static func concerns(_ status: RecipeGitStatus) -> Bool {
        status.banner != nil && place(status.state) != nil
    }

    /// Where the owner settles `state`; nil for one that waits for nobody.
    nonisolated private static func place(_ state: AutomationPushState) -> AutomationPushPlace? {
        switch state {
        case .refusedHook, .refusedSetup: .card
        case .conflict: .compare
        case .refusedRemote: .projectSetup
        default: nil
        }
    }

    /// The remote and the setup refuse every recipe of a folder alike.
    nonisolated private static func isFolderWide(_ state: AutomationPushState) -> Bool {
        state == .refusedRemote || state == .refusedSetup
    }

    /// The recipe and the kind of reason, in our words: never Go's `detail`
    /// or a hook's output, which may quote the recipe.
    nonisolated static func body(_ statuses: [RecipeGitStatus]) -> String {
        guard let first = statuses.first else { return "" }
        var subject = first.op == "delete" ? "Deletion of “\(first.name)”" : "“\(first.name)”"
        if statuses.count > 1 { subject += " and \(statuses.count - 1) more" }
        let main = first.mainBranch.isEmpty ? "main" : first.mainBranch
        let reason = switch first.state {
        case .refusedHook: "the repository's check refused it."
        case .conflict: "also changed on \(main)."
        case .refusedRemote: "\(first.folderName) does not accept pushes to \(main)."
        default: "could not push \(first.folderName) to \(main)."
        }
        return "\(subject): \(reason)"
    }

    nonisolated static func pathHash(_ path: String) -> String {
        String(SHA256.hash(data: Data(path.utf8)).map { String(format: "%02x", $0) }.joined().prefix(12))
    }

    nonisolated static func userInfo(_ notice: Notice) -> [String: Any] {
        [
            "type": pushType,
            NotificationForwarding.pushPlaceKey: notice.place.rawValue,
            NotificationForwarding.recipePathKey: notice.path,
            NotificationForwarding.automationIDKey: notice.automationID,
            NotificationForwarding.workbenchIDKey: notice.workbenchID
        ]
    }
}

extension NotificationDelegate {
    /// The place a "not pushed" notice names; nil without its keys.
    static func automationPushTarget(_ userInfo: [AnyHashable: Any]) -> AutomationPushTarget? {
        func int64(_ key: String) -> Int64? {
            userInfo[key] as? Int64 ?? (userInfo[key] as? NSNumber)?.int64Value
        }
        guard let place = (userInfo[NotificationForwarding.pushPlaceKey] as? String).flatMap(AutomationPushPlace.init),
              let path = userInfo[NotificationForwarding.recipePathKey] as? String else { return nil }
        return AutomationPushTarget(place: place, path: path,
                                    automationID: int64(NotificationForwarding.automationIDKey) ?? 0,
                                    workbenchID: int64(NotificationForwarding.workbenchIDKey) ?? 0)
    }

    /// A "not pushed" notice opens the place that settles it. Pure
    /// navigation, so no `forwarded` gate; without its keys, the tab.
    @MainActor
    static func routeAutomationPush(_ userInfo: [AnyHashable: Any], appState: AppState?) {
        appState?.bringMainWindowForward()
        if let target = automationPushTarget(userInfo) {
            appState?.openAutomationPush(target)
        } else {
            appState?.selectedDestination = .automations
        }
    }
}
