import DesignKit
import SwiftUI
import WatchtowerCore
@testable import WatchtowerDesktop

/// The Targets tab's Move to… sheet (spec 2026-12-20-personal-target-hierarchy,
/// "Targets tab: Move to"): the real `TargetMoveSheet` over sample targets.
@MainActor
enum TargetMoveSheetShotFixtures {
    private typealias Candidate = TargetMovePickerModel.Candidate

    private static let targets: [Candidate] = [
        Candidate(id: 1, text: "Team", parentID: nil, status: "in_progress"),
        Candidate(id: 2, text: "Hiring", parentID: 1, status: "todo"),
        Candidate(id: 3, text: "Offer letter", parentID: 2, status: "todo"),
        Candidate(id: 4, text: "Onboarding plan", parentID: 1, status: "todo"),
        Candidate(id: 5, text: "Q3 review", parentID: 1, status: "done"),
        Candidate(id: 6, text: "Personal", parentID: nil, status: "todo"),
        Candidate(id: 7, text: "Renew the passport", parentID: 6, status: "todo"),
        Candidate(id: 8, text: "Acme launch", parentID: nil, status: "dismissed"),
        Candidate(id: 9, text: "Hire a launch agency", parentID: 8, status: "todo")
    ]

    static var shots: [DesignShot] {
        [
            shot("target-move-sheet", model { $0.selection = 6 }),
            shot("target-move-sheet-search", model { $0.query = "hir"; $0.selection = 9 }),
            shot("target-move-sheet-show-closed", model { $0.showClosed = true; $0.selection = 5 }),
            shot("target-move-sheet-no-match", model { $0.query = "zzz" })
        ]
    }

    private static func model(_ edit: (inout TargetMovePickerModel) -> Void) -> TargetMovePickerModel {
        var model = TargetMovePickerModel(moving: 3, candidates: targets)
        edit(&model)
        return model
    }

    private static func shot(_ name: String, _ model: TargetMovePickerModel) -> DesignShot {
        DesignShot(name: name, size: NSSize(width: TargetMoveSheet.width, height: 0)) {
            AnyView(TargetMoveSheet(model: model) { _ in })
        }
    }
}
