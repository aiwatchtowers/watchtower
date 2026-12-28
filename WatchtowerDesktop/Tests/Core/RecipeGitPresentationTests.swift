import XCTest
@testable import WatchtowerCore

/// One recipe as `automations git-status --json` words it, texts included.
enum RecipeGitFixtures {
    static func status(
        path: String = "/w/acme/.watchtower/automations/triage.md",
        name: String = "Triage",
        workbenchID: Int64 = 3,
        automationID: Int64 = 7,
        op: String = "write",
        state: String = "pushed",
        line: String = "In Git · on main",
        rowLine: String = "",
        banner: [String: Any]? = nil,
        confirmPushes: Bool = false,
        deleted: Bool = false,
        mainBranch: String = "main"
    ) throws -> RecipeGitStatus {
        let object: [String: Any] = [
            "path": path, "workbench_id": workbenchID, "folder_id": 1, "folder_name": "acme-app",
            "automation_id": automationID, "name": name, "op": op, "state": state, "generation": 1,
            "main_branch": mainBranch, "line": line, "row_line": rowLine, "confirm_pushes": confirmPushes,
            "deleted": deleted, "needs_notice": false, "banner": banner ?? NSNull()
        ]
        return try JSONDecoder().decode(RecipeGitStatus.self, from: JSONSerialization.data(withJSONObject: object))
    }

    static func banner(_ title: String, _ text: String, _ buttons: [String], tooltip: String = "") -> [String: Any] {
        ["title": title, "text": text, "tooltip": tooltip, "buttons": buttons]
    }

    /// The file differs from main and its hash or text was not confirmed.
    static func notOnMain(mainBranch: String = "main") throws -> RecipeGitStatus {
        try status(op: "", state: "", line: "In Git · not on main",
                   banner: banner("Not on main yet", "This version is not on main. Confirm it to push it.", ["review"]),
                   confirmPushes: true, mainBranch: mainBranch)
    }

    static func hookRefusal() throws -> RecipeGitStatus {
        try status(state: "refused_hook", line: "In Git · not on main", rowLine: "Not pushed to main",
                   banner: banner("Not pushed to main", "The repository's check said:\ntriage.md:12: email address",
                                  ["edit"], tooltip: "pre-push"))
    }

    static func deleted(
        path: String = "/w/acme/.watchtower/automations/triage.md",
        name: String = "triage",
        workbenchID: Int64 = 3,
        state: String = "refused_hook",
        buttons: [String] = ["restore", "try_again"]
    ) throws -> RecipeGitStatus {
        try status(path: path, name: name, workbenchID: workbenchID, automationID: 0, op: "delete", state: state,
                   line: "In Git · not on main", rowLine: "Deleted here, still on main",
                   banner: banner("Deletion not pushed to main", "The repository's check said no.", buttons),
                   deleted: true)
    }
}

final class RecipeGitPresentationTests: XCTestCase {
    private typealias Git = RecipeGitFixtures

    private func automation(confirmed: Bool = true, parseError: String = "") -> Automation {
        Automation(id: 7, slug: "triage", scope: .workbench, projectID: 3, name: "Triage", approvalHash: "h2",
                   confirmedHash: confirmed ? "h2" : "h1", parseError: parseError)
    }

    private func item() -> AutomationListItem {
        AutomationListItem(automation: automation(), lastRun: nil, activeRun: nil, tokens7d: 0, badges: [], triggerText: "")
    }

    // MARK: - The card

    func testStoppedAutomationKeepsItsTitle() throws {
        let banners = RecipeGitPresentation.banners(automation(confirmed: false), try Git.notOnMain())
        XCTAssertEqual(banners, [CardBanner(
            title: "Needs your confirmation", text: "It won't run until you confirm it. Then it goes to main.",
            tooltip: "", buttons: [.review])])
        XCTAssertTrue(banners[0].isConfirmation)
        // The branch by its own name.
        XCTAssertEqual(RecipeGitPresentation.banners(automation(confirmed: false), try Git.notOnMain(mainBranch: "trunk"))
            .map(\.text), ["It won't run until you confirm it. Then it goes to trunk."])
    }

    func testStoppedAutomationWithoutPushKeepsTodaysText() throws {
        for status in [nil, try Git.status(line: "In Git · committed here, not on main yet")] {
            XCTAssertEqual(RecipeGitPresentation.banners(automation(confirmed: false), status), [CardBanner(
                title: "Needs your confirmation", text: "It won't run until you confirm it.", tooltip: "",
                buttons: [.review])])
        }
    }

    func testQueueBannerIsBelowTheConfirmation() throws {
        let banners = RecipeGitPresentation.banners(automation(confirmed: false), try Git.hookRefusal())
        XCTAssertEqual(banners.map(\.title), ["Needs your confirmation", "Not pushed to main"])
        XCTAssertEqual(banners[0].text, "It won't run until you confirm it.", "a queued text does not wait for it")
        XCTAssertEqual(banners[1], CardBanner(
            title: "Not pushed to main", text: "The repository's check said:\ntriage.md:12: email address",
            tooltip: "pre-push", buttons: [.edit]))
        XCTAssertFalse(banners[1].isConfirmation)
    }

    func testNotOnMainYetIsOneBanner() throws {
        XCTAssertEqual(RecipeGitPresentation.banners(automation(), try Git.notOnMain()), [CardBanner(
            title: "Not on main yet", text: "This version is not on main. Confirm it to push it.", tooltip: "",
            buttons: [.review])])
    }

    /// No status, one that says nothing (no git, unreadable), and a recipe
    /// whose text cannot be read.
    func testNoStatusShowsTodaysCard() throws {
        for status in [nil, try Git.status(state: "", line: "")] {
            XCTAssertEqual(RecipeGitPresentation.banners(automation(), status), [])
            XCTAssertNil(RecipeGitPresentation.cardLine(status))
            XCTAssertNil(RecipeGitPresentation.rowLine(failedRun: false, status))
            XCTAssertFalse(RecipeGitPresentation.confirmQueuesText(status))
        }
        XCTAssertEqual(RecipeGitPresentation.banners(automation(confirmed: false, parseError: "line 3"), nil), [])
        XCTAssertEqual(RecipeGitPresentation.cardLine(try Git.status()), "In Git · on main")
    }

    /// The recipe was deleted, but the list still has its automation: the
    /// deletion's banner and line are not this card's.
    func testAStatusOfADeletedRecipeIsNotTheLiveCards() throws {
        let gone = try Git.deleted()
        XCTAssertEqual(RecipeGitPresentation.banners(automation(), gone), [])
        XCTAssertNil(RecipeGitPresentation.cardLine(gone))
        XCTAssertNil(RecipeGitPresentation.rowLine(failedRun: false, gone))
        XCTAssertFalse(RecipeGitPresentation.confirmQueuesText(gone))
    }

    /// After a failed read only what the owner must settle is still said:
    /// its buttons are his only way out. The rest may be over.
    func testAFailedReadKeepsOnlyWhatWaitsForTheOwner() throws {
        let quiet = [try Git.status(), try Git.notOnMain(), try Git.status(state: "conflict"),
                     try Git.status(line: "In Git · committed here, not on main yet")]
            + (try ["", "idle", "pending", "waiting_network", "parked"].map {
                try Git.status(state: $0, banner: Git.banner("Any", "text", ["review"]))
            })
        for status in quiet {
            XCTAssertNil(RecipeGitPresentation.shown(status, readFailed: true), "\(status.state) \(status.line)")
            XCTAssertEqual(RecipeGitPresentation.shown(status, readFailed: false), status)
        }
        let waiting = try ["refused_hook", "refused_remote", "refused_setup", "conflict"].map {
            try Git.status(state: $0, banner: Git.banner("Not pushed to main", "text", ["edit"]))
        } + [try Git.deleted()]
        for status in waiting {
            XCTAssertEqual(RecipeGitPresentation.shown(status, readFailed: true), status, "\(status.state)")
        }
        XCTAssertNil(RecipeGitPresentation.shown(nil, readFailed: false))
    }

    /// Confirming an unchanged recipe is a press worth making only where it
    /// sends a text main does not have.
    func testConfirmQueuesText() throws {
        XCTAssertTrue(RecipeGitPresentation.confirmQueuesText(try Git.notOnMain()))
        for state in ["conflict", "refused_hook"] {
            XCTAssertTrue(RecipeGitPresentation.confirmQueuesText(try Git.status(state: state)), state)
        }
        for state in ["", "pending", "waiting_network", "refused_remote", "refused_setup", "pushed", "idle"] {
            XCTAssertFalse(RecipeGitPresentation.confirmQueuesText(try Git.status(state: state)), state)
        }
    }

    // MARK: - The list

    func testFailedRunKeepsTheRowLine() throws {
        let refused = try Git.hookRefusal()
        XCTAssertNil(RecipeGitPresentation.rowLine(failedRun: true, refused))
        XCTAssertEqual(RecipeGitPresentation.rowLine(failedRun: false, refused), "Not pushed to main")
        XCTAssertNil(RecipeGitPresentation.rowLine(failedRun: false, try Git.notOnMain()), "the row stays quiet")
    }

    func testDeletedRecipeStaysInItsWorkbenchSection() throws {
        let gone = try Git.deleted()
        let workbenches: [(id: Int64, name: String)] = [(id: 3, name: "acme"), (id: 4, name: "zeta")]
        let deleted = RecipeGitPresentation.deletedRows([try Git.hookRefusal(), gone])
        XCTAssertEqual(deleted, [gone])
        for items in [[item()], []] {
            let sections = AutomationListSections.make(items: items, drafts: [], deleted: deleted,
                                                       workbenches: workbenches, query: "")
            XCTAssertEqual(sections.map(\.title), ["acme"])
            XCTAssertEqual(sections.first?.deleted, [gone])
            XCTAssertEqual(sections.first?.count, items.count + 1)
        }
        // A workbench that is not listed shows none of its recipes.
        XCTAssertEqual(AutomationListSections.make(items: [], drafts: [], deleted: deleted, workbenches: [], query: ""), [])
    }

    func testDeletedRecipeIsFoundBySearch() throws {
        let deleted = [try Git.deleted(path: "/w/a/triage.md", name: "Morning mail"),
                       try Git.deleted(path: "/w/a/digest.md", name: "digest")]
        func found(_ query: String) -> [String] {
            let sections = AutomationListSections.make(
                items: [], drafts: [], deleted: deleted, workbenches: [(id: 3, name: "acme")], query: query
            )
            return sections.flatMap(\.deleted).map(\.name)
        }
        XCTAssertEqual(found("MORNING"), ["Morning mail"])
        XCTAssertEqual(found("triage"), ["Morning mail"], "by its file")
        XCTAssertEqual(found("watchtower"), [])
    }

    /// Without a banner there is nothing to decide (the deletion is on its
    /// way), so there is no row; the rest are in name order.
    func testDeletedRowsWaitForTheOwner() throws {
        let b = try Git.deleted(path: "/w/a/b.md", name: "b"), a = try Git.deleted(path: "/w/a/a.md", name: "a")
        let moving = try Git.status(automationID: 0, op: "delete", state: "pending", deleted: true)
        XCTAssertEqual(RecipeGitPresentation.deletedRows([b, moving, a]), [a, b])
    }

    // MARK: - The deleted recipe's card

    func testDeletedCardButtonsPerState() throws {
        let cases: [(String, [String], [RecipeGitStatus.Button])] = [
            ("conflict", ["compare"], [.compare]),
            ("refused_hook", ["restore", "try_again"], [.restore, .tryAgain]),
            ("idle", ["restore", "try_again"], [.restore, .tryAgain]),
            ("refused_remote", ["project_setup"], [.projectSetup]),
            ("refused_setup", ["try_again"], [.tryAgain])
        ]
        for (state, words, buttons) in cases {
            let banner = RecipeGitPresentation.deletedBanner(try Git.deleted(state: state, buttons: words))
            XCTAssertEqual(banner?.buttons, buttons, state)
        }
        XCTAssertEqual(RecipeGitPresentation.deletedLine, "Deleted on this Mac. It no longer runs here.")
        XCTAssertEqual([RecipeGitStatus.Button.edit, .compare, .review, .restore, .projectSetup, .tryAgain].map(\.title),
                       ["Edit", "Compare…", "Review…", "Restore", "Project Setup…", "Try Again"])
    }
}
