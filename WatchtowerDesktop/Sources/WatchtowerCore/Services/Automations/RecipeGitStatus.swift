import Foundation

/// `automation_pushes.state`. Raw, so a state a newer CLI writes is kept as it
/// came instead of failing the whole read.
package struct AutomationPushState: RawRepresentable, Hashable, Sendable, Decodable {
    package let rawValue: String

    package init(rawValue: String) {
        self.rawValue = rawValue
    }

    /// Nothing was queued for the recipe.
    package static let none = Self(rawValue: "")
    package static let pending = Self(rawValue: "pending")
    package static let waitingNetwork = Self(rawValue: "waiting_network")
    package static let refusedHook = Self(rawValue: "refused_hook")
    package static let conflict = Self(rawValue: "conflict")
    package static let refusedRemote = Self(rawValue: "refused_remote")
    package static let refusedSetup = Self(rawValue: "refused_setup")
    package static let pushed = Self(rawValue: "pushed")
    package static let idle = Self(rawValue: "idle")
}

/// One recipe of `automations git-status --json`: the card's line, the banner
/// and the row's line, all worded by Go (spec §6).
package struct RecipeGitStatus: Decodable, Equatable, Sendable, Identifiable {
    package enum Button: String, Decodable, Sendable {
        case edit, compare, review, restore
        case projectSetup = "project_setup"
        case tryAgain = "try_again"
    }

    package struct Banner: Decodable, Equatable, Sendable {
        package let title: String
        package let text: String
        package let tooltip: String
        /// A button this build does not know is left out: it could not act on it.
        package let buttons: [Button]

        enum CodingKeys: String, CodingKey { case title, text, tooltip, buttons }

        package init(title: String, text: String, tooltip: String = "", buttons: [Button] = []) {
            self.title = title
            self.text = text
            self.tooltip = tooltip
            self.buttons = buttons
        }

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            title = try c.decode(String.self, forKey: .title)
            text = try c.decodeIfPresent(String.self, forKey: .text) ?? ""
            tooltip = try c.decodeIfPresent(String.self, forKey: .tooltip) ?? ""
            buttons = try (c.decodeIfPresent([String].self, forKey: .buttons) ?? []).compactMap(Button.init(rawValue:))
        }
    }

    package let path: String
    package let workbenchID: Int64
    package let folderID: Int64
    package let folderName: String
    /// 0: the recipe is deleted and only its queue row is left.
    package let automationID: Int64
    package let name: String
    /// `write` or `delete`; "" when nothing was queued.
    package let op: String
    package let state: AutomationPushState
    /// The save number the row was read at; 0 when nothing was queued.
    package let generation: Int64
    /// The folder was brought into step after the push; until then a pushed
    /// recipe may still be untracked there. An older CLI does not say: true.
    package let synced: Bool
    package let mainBranch: String
    package let line: String
    package let banner: Banner?
    package let rowLine: String
    /// Confirming the recipe as it is also pushes it (D10).
    package let confirmPushes: Bool
    package let deleted: Bool
    /// The row has a banner and the owner was not told about it yet.
    package let needsNotice: Bool

    package var id: String { path }
    /// The file's name without `.md`.
    package var fileStem: String { ((path as NSString).lastPathComponent as NSString).deletingPathExtension }

    enum CodingKeys: String, CodingKey {
        case path, name, op, state, generation, synced, line, banner, deleted
        case workbenchID = "workbench_id", folderID = "folder_id", folderName = "folder_name"
        case automationID = "automation_id", mainBranch = "main_branch", rowLine = "row_line"
        case confirmPushes = "confirm_pushes", needsNotice = "needs_notice"
    }

    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        path = try c.decode(String.self, forKey: .path)
        workbenchID = try c.decodeIfPresent(Int64.self, forKey: .workbenchID) ?? 0
        folderID = try c.decodeIfPresent(Int64.self, forKey: .folderID) ?? 0
        folderName = try c.decodeIfPresent(String.self, forKey: .folderName) ?? ""
        automationID = try c.decodeIfPresent(Int64.self, forKey: .automationID) ?? 0
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
        op = try c.decodeIfPresent(String.self, forKey: .op) ?? ""
        state = AutomationPushState(rawValue: try c.decodeIfPresent(String.self, forKey: .state) ?? "")
        generation = try c.decodeIfPresent(Int64.self, forKey: .generation) ?? 0
        synced = try c.decodeIfPresent(Bool.self, forKey: .synced) ?? true
        mainBranch = try c.decodeIfPresent(String.self, forKey: .mainBranch) ?? ""
        line = try c.decodeIfPresent(String.self, forKey: .line) ?? ""
        banner = try c.decodeIfPresent(Banner.self, forKey: .banner)
        rowLine = try c.decodeIfPresent(String.self, forKey: .rowLine) ?? ""
        confirmPushes = try c.decodeIfPresent(Bool.self, forKey: .confirmPushes) ?? false
        deleted = try c.decodeIfPresent(Bool.self, forKey: .deleted) ?? false
        needsNotice = try c.decodeIfPresent(Bool.self, forKey: .needsNotice) ?? false
    }
}

/// `automations git-status --compare <path> --json`: both texts, and the blob
/// and save number a keep choice passes back. A nil text = no such file.
package struct RecipeComparison: Decodable, Equatable, Sendable {
    package let mainText: String?
    package let mineText: String?
    /// "" = main has no such file; still passed back, as `--main-blob ""`.
    package let mainBlob: String
    package let generation: Int64

    enum CodingKeys: String, CodingKey {
        case generation
        case mainText = "main_text", mineText = "mine_text", mainBlob = "main_blob"
    }
}

/// The owner's choice about a conflict or a refused deletion
/// (`automations push-resolve`). The keep choices carry what the compare panel
/// showed, so Go refuses one made about another text.
package enum PushChoice: Equatable, Sendable {
    case keepMine(mainBlob: String, generation: Int64)
    case takeMain(mainBlob: String, generation: Int64)
    case restore
}

/// `automations push --json`: what one run did. `busy`: another process has
/// the queue and nothing was done; not an error.
package struct PushReport: Decodable, Equatable, Sendable {
    package struct Result: Decodable, Equatable, Sendable {
        package let path: String
        package let workbenchID: Int64
        package let op: String
        package let state: AutomationPushState
        package let detail: String
        package let generation: Int64

        enum CodingKeys: String, CodingKey {
            case path, op, state, detail, generation
            case workbenchID = "workbench_id"
        }
    }

    package let busy: Bool
    package let results: [Result]
}

/// Where the Automations page opens for a "not pushed" notice.
package struct AutomationPushRequest: Equatable, Sendable {
    package enum Place: Equatable, Sendable { case card, compare }

    package let path: String
    /// 0: the recipe is deleted.
    package let automationID: Int64
    package let workbenchID: Int64
    package let place: Place

    package init(path: String, automationID: Int64, workbenchID: Int64, place: Place) {
        self.path = path
        self.automationID = automationID
        self.workbenchID = workbenchID
        self.place = place
    }
}
