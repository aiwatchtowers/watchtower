import XCTest
import WatchtowerCore
import WatchtowerInterface

/// Home's "Dismiss all older than 30 days" plan (Home switches spec §1, D6):
/// only pending approvals stamped more than 30 × 24 h before the read's
/// `BuiltAt`, native or drawn by the Needs approval recipe, oldest first,
/// from the feed it is given alone. Times are seeded from now.
final class HomeDismissPlanTests: XCTestCase {
    private let builtAt = Date()

    private func stamp(days: Double) -> String {
        ISO8601DateFormatter().string(from: builtAt.addingTimeInterval(-days * 86400))
    }

    private static func folder(_ id: Int64, kind: FolderKind, parent: Int64?, hidden: Bool = false) -> Folder {
        Folder(id: id, kind: kind, slug: "f\(id)", title: "Folder \(id)", icon: "", parentID: parent, position: 0,
               hidden: hidden, ownHidden: hidden, count: 0, waiting: 0, waitingOlder: 0)
    }

    private static let folders = [
        folder(1, kind: .root, parent: nil),
        folder(2, kind: .approvals, parent: 1),
        folder(3, kind: .owner, parent: 1, hidden: true)
    ]

    private func feed(_ cards: [Card]) -> Feed {
        Feed(v: 1, builtAt: ISO8601DateFormatter().string(from: builtAt), folders: Self.folders, cards: cards)
    }

    private static func ref(_ kind: RefKind, _ id: Int64, stamp: String = "") -> RefFacts {
        RefFacts(kind: kind, id: id, open: true, waits: true, reply: kind == .inboxItem, replyWaiting: false, link: "",
                 triggerType: "", custom: false, linkedTargetID: 0, ideaKind: "", ideaStatus: "", title: "Colleague A",
                 subtitle: "", stamp: stamp, older: false)
    }

    private static func approval(_ status: String) -> Approval {
        Approval(tool: "create_target", title: "Create target “Rotate acme keys”", summary: "", argsSHA256: "abc",
                 status: status, error: "", proposer: "agent", reason: "", editOnMac: false, recipient: "", target: "",
                 targetNote: "", targetUntil: "", superseded: false, disclosure: "", recipeText: "", diff: [],
                 recipeClipped: false)
    }

    /// A waiting card `days` old; Go flags it older past 7 days.
    private func card(
        _ id: String, kind: CardKind, days: Double, folder: Int64 = 2, refs: [RefFacts] = [], approval: Approval? = nil
    ) -> Card {
        Card(id: id, folderID: folder, cardKind: kind, title: id, sourceLine: "", preview: "", stamp: stamp(days: days),
             living: false, unread: true, priority: "medium", pinned: false, waiting: 1, waitingOlder: days > 7 ? 1 : 0,
             group: .waiting, blocks: "", body: "", bodyClipped: false, link: "", contentHash: "", actions: [],
             refFacts: refs, approval: approval)
    }

    private func pending(_ id: Int64, days: Double, folder: Int64 = 2) -> Card {
        card("a\(id)", kind: .approvalNative, days: days, folder: folder, refs: [Self.ref(.action, id)],
             approval: Self.approval("pending"))
    }

    func testOnlyPendingApprovalsOlderThanThirtyDays() {
        var thread = card("o7", kind: .artifact, days: 40, refs: [Self.ref(.inboxItem, 4, stamp: stamp(days: 40))])
        thread.refFacts[0].older = true
        let plan = HomeDismissPlan.ids(feed([
            pending(1, days: 31),
            pending(2, days: 29),
            card("a3", kind: .approvalNative, days: 40, refs: [Self.ref(.action, 3)], approval: Self.approval("failed")),
            card("r4", kind: .reminder, days: 40, refs: [Self.ref(.reminder, 4)]),
            thread
        ]))
        XCTAssertEqual(plan, [1])
    }

    func testRecipeDrawnRowsIncluded() {
        var recipe = card("o5", kind: .artifact, days: 35, refs: [Self.ref(.action, 42, stamp: stamp(days: 35))],
                          approval: Self.approval("pending"))
        recipe.automation = CardAutomation(id: 9, name: "Needs approval", builtinID: "needs-approval", runID: 1)
        XCTAssertEqual(HomeDismissPlan.ids(feed([recipe])), [42])
    }

    /// I1: a recipe-drawn approval is planned by its proposal's
    /// `created_at` (the stamp of the action ref `Approval.actionID` names),
    /// never its artifact's write, which every redraw moves forward. A fresh
    /// artifact over a 40-day proposal is planned (Go flags it older); an
    /// old artifact over a fresh proposal is not (Go keeps it New).
    func testRecipeDrawnRowAgedByItsAction() {
        func recipe(_ id: String, action: Int64, artifactDays: Double, actionDays: Double) -> Card {
            var card = card(id, kind: .artifact, days: artifactDays, refs: [Self.ref(.action, action, stamp: stamp(days: actionDays))],
                            approval: Self.approval("pending"))
            card.automation = CardAutomation(id: 9, name: "Needs approval", builtinID: "needs-approval", runID: 1)
            card.approval?.actionID = action
            card.waitingOlder = actionDays > 7 ? 1 : 0
            return card
        }
        XCTAssertEqual(HomeDismissPlan.ids(feed([recipe("o5", action: 42, artifactDays: 1, actionDays: 40)])), [42])
        XCTAssertEqual(HomeDismissPlan.ids(feed([recipe("o6", action: 43, artifactDays: 40, actionDays: 1)])), [])
    }

    /// M-e: a recipe card's proposal is the one Go names in
    /// `Approval.actionID`, not the document's first action ref; without
    /// that id (an older tower) the action ref stands in.
    func testRecipeCardPlansTheProposalGoNames() {
        var named = card("o5", kind: .artifact, days: 40, refs: [Self.ref(.action, 7, stamp: stamp(days: 40)),
                                                                 Self.ref(.action, 42, stamp: stamp(days: 40))],
                         approval: Self.approval("pending"))
        named.approval?.actionID = 42
        XCTAssertEqual(HomeDismissPlan.ids(feed([named])), [42])
        var unnamed = named
        unnamed.approval?.actionID = nil
        XCTAssertEqual(HomeDismissPlan.ids(feed([unnamed])), [7])
    }

    func testOldestFirst() {
        let plan = HomeDismissPlan.ids(feed([pending(1, days: 33), pending(2, days: 60), pending(3, days: 45)]))
        XCTAssertEqual(plan, [2, 3, 1])
    }

    /// Spec `planIsFixedAtThePress`: the plan is the read's at the press; a
    /// later read that adds a 31-day row does not change it.
    func testPlanIsFixedAtThePress() {
        let first = feed([pending(1, days: 40)])
        let plan = HomeDismissPlan.ids(first)
        _ = HomeDismissPlan.ids(feed([pending(1, days: 40), pending(2, days: 31)]))
        XCTAssertEqual(plan, [1])
        XCTAssertEqual(HomeDismissPlan.ids(first), [1])
    }

    func testPlannedFromTheFeedItIsGiven() {
        let one = feed([pending(1, days: 40)])
        let two = feed([pending(2, days: 50), pending(3, days: 31)])
        XCTAssertEqual(HomeDismissPlan.ids(one), [1])
        XCTAssertEqual(HomeDismissPlan.ids(two), [2, 3])
        XCTAssertEqual(HomeDismissPlan.ids(one), [1], "no state carried between plans")
    }

    /// Review Focus 3: a proposal in a hidden folder is not listed under All, so it is not planned.
    func testHiddenFolderIsNotPlanned() {
        XCTAssertEqual(HomeDismissPlan.ids(feed([pending(1, days: 40, folder: 3), pending(2, days: 40)])), [2])
    }

    func testUnparseableBuiltAtPlansNothing() {
        var broken = feed([pending(1, days: 40)])
        broken.builtAt = "not a time"
        XCTAssertEqual(HomeDismissPlan.ids(broken), [])
    }

    func testRowWithoutStampNotPlanned() {
        var unstamped = pending(1, days: 40)
        unstamped.stamp = ""
        XCTAssertEqual(HomeDismissPlan.ids(feed([unstamped])), [])
    }
}
