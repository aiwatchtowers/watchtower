import SwiftUI
import WatchtowerCore

/// The ask's questions above the spec review screen's verdicts, on every
/// step (board #2787): they keep Request changes and Approve off until they
/// are answered, so they sit next to them. `card` is the drawer's own
/// question card over the ask's draft. It folds to its title line; a long
/// card scrolls in its own box, so the step above keeps its room.
struct SpecReviewQuestionsPanel<Card: View>: View {
    let model: SpecReviewModel
    @ViewBuilder let card: () -> Card
    @State private var cardHeight: CGFloat = 0

    private let maxCardHeight: CGFloat = 240

    var body: some View {
        let open = model.questionsOpen
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Button { model.questionsOpen.toggle() } label: {
                HStack(spacing: Spacing.compact) {
                    Image(systemName: open ? "chevron.down" : "chevron.right")
                        .font(.caption2.weight(.semibold))
                        .foregroundStyle(.secondary)
                        .frame(width: IconSize.chevron)
                    Text(SpecReviewPresentation.questionsTitle(
                        count: model.ask.payload.questions.count, answered: !model.questionsUnanswered
                    ))
                    .font(.callout.weight(.semibold))
                    Spacer(minLength: 0)
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help(open ? "Hide the agent's questions" : "Show the agent's questions")
            if open {
                ScrollView {
                    card()
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .onGeometryChange(for: CGFloat.self, of: { $0.size.height }, action: { cardHeight = $0 })
                }
                .frame(height: min(cardHeight, maxCardHeight))
            }
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.regular)
    }
}
