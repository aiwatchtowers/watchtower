import SwiftUI
import WatchtowerCore

/// Remove's question, in the words of screen 31. Shown before anything is
/// turned off, and only when there is something to say.
struct ModuleRemovalQuestion: Equatable {
    let row: ModuleRow
    let dependents: [FeatureDependents.Dependent]
    let losesJiraComments: Bool

    /// What the owner is shown, for `ModuleStateStore.remove`.
    var asked: RemovalPreview { .ask(dependents, losesJiraComments: losesJiraComments) }

    static let jiraComments = "Mentions in Jira comments stop reaching your Inbox."

    var title: String { "Remove \(row.name)?" }

    var message: String {
        var lines: [String] = []
        if !dependents.isEmpty {
            lines.append(FeatureManagerSection.cascadeMessage(
                featureID: row.switchIDs.first ?? "", dependents: dependents))
        }
        if losesJiraComments { lines.append(Self.jiraComments) }
        return lines.joined(separator: "\n")
    }

    /// Leaves the dependants' switches alone.
    var removeOnlyLabel: String { dependents.isEmpty ? "Remove \(row.name)" : "Remove only \(row.name)" }

    /// nil with no dependants: there is nothing more to turn off.
    var removeAllLabel: String? {
        guard !dependents.isEmpty else { return nil }
        let count = dependents.count
        return "Remove \(row.name) and turn off \(count) dependent\(count == 1 ? "" : "s")"
    }
}

extension View {
    /// Cancel only clears the question.
    func moduleRemovalDialog(
        _ question: Binding<ModuleRemovalQuestion?>, onAnswer: @escaping (ModuleRemovalQuestion, _ withDependents: Bool) -> Void
    ) -> some View {
        confirmationDialog(
            question.wrappedValue?.title ?? "",
            isPresented: Binding(
                get: { question.wrappedValue != nil },
                set: { if !$0 { question.wrappedValue = nil } }
            ),
            titleVisibility: .visible,
            presenting: question.wrappedValue
        ) { asked in
            Button(asked.removeOnlyLabel) { onAnswer(asked, false) }
            if let all = asked.removeAllLabel {
                Button(all) { onAnswer(asked, true) }
            }
            Button("Cancel", role: .cancel) {}
        } message: { asked in
            Text(asked.message)
        }
    }
}
