import DesignKit
import SwiftUI
import WatchtowerCore

/// A criterion opened from the side panel: its verdict, why, evidence and history; ‹ Status goes back. Edit… opens
/// the goal editor; there is no Mark met (D3): only the judge marks a criterion.
struct WatchmanCriterionDetail: View {
    let model: WatchmanSessionViewModel
    let criterionID: Int64
    let actions: WatchmanSessionActions

    var body: some View {
        WatchmanBackLink(model: model)
        if let panel = model.panel, let index = panel.criteria.firstIndex(where: { $0.id == criterionID }) {
            let criterion = panel.criteria[index]
            HStack {
                WatchmanPanelHeader(title: WatchmanSessionCopy.criterionTitle(index: index + 1, total: panel.criteria.count))
                Text(WatchmanSessionCopy.verdict(criterion.verdict))
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(WatchmanMarks.tone(criterion.verdict))
                    .padding(.top, Spacing.medium)
            }
            WatchmanDetailText(text: criterion.text, emphasized: true)
            WatchmanPanelHeader(title: WatchmanSessionCopy.why)
            WatchmanDetailText(text: criterion.why.isEmpty ? WatchmanSessionCopy.notJudged : criterion.why)
            WatchmanPanelHeader(title: WatchmanSessionCopy.evidence)
            evidence(criterion)
            WatchmanPanelHeader(title: WatchmanSessionCopy.history)
            ForEach(criterion.history) { event in
                WatchmanPanelRow(mark: WatchmanMarks.verdict(event.verdict), tone: WatchmanMarks.tone(event.verdict),
                                 text: event.why.isEmpty ? WatchmanSessionCopy.verdict(event.verdict) : event.why,
                                 meta: WatchmanSessionCopy.historyLine(event, calendar: model.calendar))
            }
            Button(WatchmanSessionCopy.editCriterion, action: actions.editGoal)
                .buttonStyle(.kitQuiet)
                .padding(Spacing.regular)
        }
    }

    @ViewBuilder private func evidence(_ criterion: WatchmanGoalPanel.Criterion) -> some View {
        if let evidence = criterion.evidence {
            if evidence.isEmpty {
                WatchmanPanelRow(mark: "○", text: WatchmanSessionCopy.noEvidence)
            }
            ForEach(Array(evidence.enumerated()), id: \.offset) { _, item in
                WatchmanPanelRow(mark: "⌥", text: item.label.isEmpty ? item.ref : item.label,
                                 meta: item.label.isEmpty ? "" : item.ref)
            }
        } else {
            WatchmanPanelRow(mark: "!", tone: Tone.warning, text: WatchmanSessionCopy.evidenceUnreadable)
        }
    }
}

/// "‹ Status": back from a drill-in to the panel's status list.
struct WatchmanBackLink: View {
    let model: WatchmanSessionViewModel

    var body: some View {
        Button("‹ \(WatchmanSessionCopy.status)", action: model.back)
            .buttonStyle(.link)
            .font(.caption)
            .padding(.horizontal, Spacing.regular)
    }
}

/// A drill-in's paragraph: the whole text, never cut.
struct WatchmanDetailText: View {
    let text: String
    var emphasized = false

    var body: some View {
        Text(text)
            .font(emphasized ? .callout.weight(.medium) : .callout)
            .fixedSize(horizontal: false, vertical: true)
            .textSelection(.enabled)
            .padding(.horizontal, Spacing.regular)
    }
}
