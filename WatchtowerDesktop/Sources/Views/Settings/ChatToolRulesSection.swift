import SwiftUI
import WatchtowerCore

/// Settings → Profile → Allowed without asking (mockup §4): the chat's
/// "Allow always" rules, one row each, with Remove. A failure shows the
/// CLI's error in place of the row's button.
struct ChatToolRulesSection: View {
    @State private var model: ChatToolRulesModel

    init(model: ChatToolRulesModel? = nil) {
        _model = State(initialValue: model ?? ChatToolRulesModel(
            service: ChatToolRulesService(runner: ProcessCLIRunner.makeDefault())))
    }

    var body: some View {
        Section {
            if let loadError = model.loadError {
                Text(loadError).font(.caption).foregroundStyle(.red)
            } else if !model.hasLoaded {
                Text("Loading…").foregroundStyle(.secondary)
            } else if model.rules.isEmpty {
                Text(ChatToolRulesCopy.empty).foregroundStyle(.secondary)
            }
            ForEach(model.rules) { rule in
                row(rule)
            }
        } header: {
            Text(ChatToolRulesCopy.title)
        } footer: {
            Text(ChatToolRulesCopy.footer)
        }
        .task { await model.load() }
    }

    private func row(_ rule: ChatToolRule) -> some View {
        HStack(spacing: Spacing.medium) {
            Text(rule.kindLabel).foregroundStyle(.secondary).frame(width: 64, alignment: .leading)
            Text(rule.pattern)
                .font(.body.monospaced())
                .lineLimit(1)
                .truncationMode(.middle)
                .help(rule.pattern)
            Spacer()
            Text(rule.createdLabel()).font(.caption).foregroundStyle(.secondary)
            let failure = model.removeError(for: rule.id)
            if let error = failure {
                Text(error).font(.caption).foregroundStyle(.red).lineLimit(2)
            }
            Button(failure == nil ? "Remove" : "Retry") { Task { await model.remove(rule) } }
                .buttonStyle(.kitSecondary)
                .disabled(model.removing.contains(rule.id))
        }
    }
}

/// The section's copy, verbatim from the mockup (§4).
enum ChatToolRulesCopy {
    static let title = "Allowed without asking"
    static let empty = "Nothing yet. Choose Allow always on a chat card to add a rule."
    static let footer = "Rules come from \"Allow always\" on a chat card. A chat asks again once a rule is removed."
}
