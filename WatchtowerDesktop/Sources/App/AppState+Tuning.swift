import Foundation
import WatchtowerCore

extension AppState {
    /// What a removed workbench takes with it: its code questions and
    /// usages, its review, its tuning panel and remembered tuning session.
    func wireWorkbenchRemoved(_ vm: WorkbenchesViewModel) {
        vm.onWorkbenchRemoved = { [weak codeQuestionCenter, weak codeUsagesCenter, weak vm] id in
            codeQuestionCenter?.workbenchRemoved(id)
            codeUsagesCenter?.workbenchRemoved(id)
            vm?.reviewer?.workbenchRemoved(id)
            vm?.tuningWorkbenchRemoved(id)
            vm?.analyticsScroll[id] = nil
        }
    }
}
