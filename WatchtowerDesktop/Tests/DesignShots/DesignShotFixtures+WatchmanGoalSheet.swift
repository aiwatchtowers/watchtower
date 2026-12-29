import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// The hand-over sheet with its goal (spec 2026-12-09-watchman-mode §3,
/// `docs/design/mockups/watchman-mode/` §3): the real `WatchmanArmSheet`.
/// Sample data only.
@MainActor
enum WatchmanGoalSheetShotFixtures {
    private static let criteria = ["Settings export to a JSON file", "Import restores every setting", "Tests and lint pass"]

    static var shots: [DesignShot] {
        [
            shot("hand-over-sheet-goal", model(.fixed(.umbrella))),
            shot("hand-over-sheet-goal-picker", model(.ask, reviews: ask)),
            shot("hand-over-sheet-reviews-ask", model(.fixed(.umbrella), reviews: ask)),
            shot("hand-over-sheet-reviews-fixed", model(.fixed(.umbrella), reviews: .fixed(WatchmanSetupFixtures.mockupReviews))),
            shot("hand-over-sheet-reviews-unread", model(.fixed(.umbrella), reviews: .unread("database is locked"))),
            shot("hand-over-sheet-reviews-set-elsewhere", reviewsStale(), error: WatchmanArmingCopy.reviewsSetElsewhere),
            shot("hand-over-sheet-goal-merges-main", model(.fixed(.all)), error: WatchmanArmingCopy.mergingSetElsewhere),
            shot("hand-over-sheet-goal-instruction-changed", model(.fixed(.umbrella)), content: changed),
            shot("hand-over-sheet-goal-taken-back", takenBack(), content: .goal(subject: "#412 Export settings"),
                 error: WatchmanArmingCopy.goalTakenBack),
            shot("hand-over-sheet-goal-drafting", model(.fixed(.umbrella), stored: false, draft: .running)),
            shot("hand-over-sheet-goal-draft-failed", model(.fixed(.umbrella), stored: false, draft: .failed)),
            shot("hand-over-sheet-goal-stale", stale(), content: .goal(subject: "#412 Export settings"),
                 error: WatchmanArmingCopy.changedElsewhere),
            shot("hand-over-sheet-target", model(.ask, scope: .target(9)), content: target),
            shot("hand-over-sheet-tray-left-out", nil, content: tray(["#412 Export settings", "#415 Fix the login redirect"])),
            shot("hand-over-sheet-tray-reviews-left-out", nil, content: .handOver(
                .allRunning, workbench: nil, reply: WatchmanArmReply(), subject: "", sessions: ["#412 Export settings"],
                leftOut: WatchmanLeftOut(reviewsUnset: 2))),
            shot("hand-over-sheet-tray-no-goal", nil, content: tray([]))
        ]
    }

    private static func tray(_ sessions: [String]) -> WatchmanArmSheetContent {
        .handOver(.allRunning, workbench: nil, reply: WatchmanArmReply(), subject: "", sessions: sessions,
                  leftOut: WatchmanLeftOut(noGoal: 2, mergingUnset: 1))
    }

    private static let ask = WatchmanArmSheetModel.Reviews.ask(
        missing: WatchmanReviewDoc.allCases, hint: WatchmanSetupFixtures.reviewLastHint)

    private static func model(
        _ merging: WatchmanArmSheetModel.Merging,
        reviews: WatchmanArmSheetModel.Reviews = .none,
        scope: WatchmanArmScope = .session(412),
        stored: Bool = true,
        draft: WatchmanArmSheetModel.DraftState = .none
    ) -> WatchmanArmSheetModel {
        WatchmanArmSheetModel(
            snapshot: WatchmanGoalSnapshot(
                scope: scope, workbenchID: 1, sessionTarget: 9, text: "Export settings",
                goal: stored ? "Settings can be exported and imported" : nil, criteria: stored ? criteria : [],
                revision: stored ? 1 : 0),
            save: scope == .target(9) ? .goalThenArm : .handOver, merging: merging, reviews: reviews,
            reviewPreFill: WatchmanSetupFixtures.mockupReviews, draft: draft)
    }

    private static func reviewsStale() -> WatchmanArmSheetModel {
        // Mockup §6: the rows the owner picked in, refused by Go.
        let model = model(.fixed(.umbrella), reviews: ask)
        model.markReviewsStale()
        return model
    }

    private static func stale() -> WatchmanArmSheetModel {
        let model = model(.fixed(.off))
        model.markStale()
        return model
    }

    private static func takenBack() -> WatchmanArmSheetModel {
        let model = model(.fixed(.off))
        model.markTakenBack()
        return model
    }

    private static let changed = WatchmanArmSheetContent.handOver(
        .session(412), workbench: "acme-web", reply: WatchmanArmReply(firstTime: false), subject: "#412 Export settings",
        sessions: [], notice: WatchmanArmingCopy.instructionChanged("Keep the old file format readable"))

    private static let firstTime = WatchmanArmSheetContent.handOver(
        .session(412), workbench: "acme-web",
        reply: WatchmanArmReply(protectionWarning: WatchmanArmingCopy.protectionWarning, protectionRepos: ["/code/acme-web"]),
        subject: "#412 Export settings", sessions: ["#412 Export settings"])

    private static let target = WatchmanArmSheetContent.handOver(
        .target(9), workbench: "acme-web", reply: WatchmanArmReply(firstTime: false), subject: "#9 Export settings", sessions: [])

    private static func shot(
        _ name: String, _ model: WatchmanArmSheetModel?, content: WatchmanArmSheetContent = firstTime, error: String? = nil
    ) -> DesignShot {
        DesignShot(name: name, size: NSSize(width: 480, height: 0)) {
            AnyView(
                WatchmanArmSheet(content: content, error: error, goal: model, onProjectSettings: { _ in },
                                 onAcceptRisk: { _ in }, onCancel: {}, onConfirm: { _ in })
                    .frame(maxWidth: .infinity, alignment: .topLeading)
                    .detailBackground())
        }
    }
}
