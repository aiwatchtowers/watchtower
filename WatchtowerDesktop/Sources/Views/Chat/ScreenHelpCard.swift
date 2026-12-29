import DesignKit
import SwiftUI

/// The card the menu's "?" opens beside it, over the tab (quiet start spec §4.1): ready questions, a field for the
/// owner's own, and the guide. Without the provider's tool the questions open the guide and **Set Up AI** takes the
/// field's place.
struct ScreenHelpCard: View {
    @Environment(AppState.self) private var appState
    let destination: SidebarDestination
    @State var text = ""

    private static let width: CGFloat = 320

    var body: some View {
        let help = ScreenHelpTable.help(for: destination)
        let isToolMissing = appState.screenHelp.isToolMissing
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(help.title).font(.headline)
            ForEach(help.questions, id: \.text) { question in
                ScreenQuestionRow(question: question, opensGuide: isToolMissing && question.action == .ask) {
                    Task { await appState.press(question) }
                }
            }
            if isToolMissing {
                Text("AI isn't set up. Questions open the guide.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                HStack {
                    Button("Set Up AI") { appState.setUpAIFromScreenHelp() }
                        .buttonStyle(.kitSecondary)
                    Spacer(minLength: Spacing.regular)
                    readTheGuide
                }
            } else {
                TextField("Ask about this screen", text: $text)
                    .textFieldStyle(.kit)
                    .onSubmit { Task { await appState.sendFromScreenHelp(text) } }
                readTheGuide
            }
        }
        .controlSize(.small)
        .padding(Spacing.large)
        .frame(width: Self.width, alignment: .leading)
        .onExitCommand { appState.closeScreenHelp() }
        .accessibilityElement(children: .contain)
        .accessibilityLabel(help.title)
    }

    private var readTheGuide: some View {
        Button { appState.openGuideFromScreenHelp() } label: {
            HStack(spacing: Spacing.small) {
                Text("Read the guide")
                OpensInBrowserMark()
            }
            .font(.caption)
            .foregroundStyle(.secondary)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .help("Open the user guide in the browser")
    }
}

/// One ready question; the arrow says that it opens the guide in the browser.
struct ScreenQuestionRow: View {
    let question: ScreenQuestion
    let opensGuide: Bool
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            HStack(spacing: Spacing.regular) {
                Text(question.text)
                    .multilineTextAlignment(.leading)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 0)
                if opensGuide { OpensInBrowserMark().foregroundStyle(.secondary) }
            }
            .font(.callout)
            .kitRow(isSelected: false)
            .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.row, style: .continuous))
        }
        .buttonStyle(.plain)
        .help(opensGuide ? "Open this question's section of the guide in the browser" : "")
    }
}

private struct OpensInBrowserMark: View {
    var body: some View {
        Image(systemName: "arrow.up.right")
            .font(.caption2)
            .accessibilityHidden(true)
    }
}
