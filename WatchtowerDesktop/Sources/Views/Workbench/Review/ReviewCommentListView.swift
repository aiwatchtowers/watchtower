import ChatUI
import SwiftUI
import WatchtowerCore

/// The selected file's comments under the diff (board #328): a draft is
/// edited in place; a carried one shows the agent's reply with Resolve and
/// Edit; an outdated one quotes the lines it lost, with Resolve. A failed
/// write lands in the model's `lastError` (the pane's banner).
struct ReviewCommentListView: View {
    let model: ReviewChangesModel
    let path: String

    private var shown: [ReviewComment] {
        model.comments.filter { $0.path == path && $0.status != .resolved }
    }

    private var resolvedByAgent: [ReviewComment] { model.agentResolved.filter { $0.path == path } }
    private var undone: [ReviewRevert] { model.reverts.filter { $0.path == path } }

    var body: some View {
        if !shown.isEmpty || !resolvedByAgent.isEmpty || !undone.isEmpty {
            ScrollView {
                VStack(alignment: .leading, spacing: 8) {
                    ForEach(shown) { comment in
                        ReviewCommentRow(model: model, comment: comment)
                    }
                    if !resolvedByAgent.isEmpty {
                        Text("Resolved by the agent").font(.caption.weight(.semibold))
                        ForEach(resolvedByAgent) { ResolvedByAgentRow(model: model, comment: $0) }
                    }
                    ReviewUndoneList(reverts: undone)
                }
                .padding(8)
            }
            .frame(maxHeight: 220)
        }
    }
}

/// A comment the agent answered and resolved: the reply, and Reopen to take
/// it back into the open round.
private struct ResolvedByAgentRow: View {
    let model: ReviewChangesModel
    let comment: ReviewComment

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 6) {
                Text(comment.startLine == comment.endLine ? "Line \(comment.startLine)" : "Lines \(comment.startLine)–\(comment.endLine)")
                    .font(.caption.monospacedDigit())
                    .foregroundStyle(.secondary)
                Spacer()
                // A failure lands in lastError, the pane's banner.
                Button("Reopen") { Task { try? await model.reopen(comment.id) } }
                    .controlSize(.small)
                    .disabled(model.round?.status != "open")
            }
            Text(comment.body).foregroundStyle(.secondary)
            let reply = model.agentReply(for: comment)
            if !reply.isEmpty {
                Text("Agent: \(reply)").font(.callout).foregroundStyle(.secondary)
            }
        }
        .padding(8)
        .background(Color.primary.opacity(0.04), in: RoundedRectangle(cornerRadius: 6))
    }
}

private struct ReviewCommentRow: View {
    let model: ReviewChangesModel
    let comment: ReviewComment
    @State private var text = ""
    @State private var editing = false

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 6) {
                lineLabel
                Text(comment.status.rawValue.capitalized)
                    .font(.caption2.weight(.semibold))
                    .foregroundStyle(.secondary)
                Spacer()
                actions
            }
            .controlSize(.small)
            switch comment.status {
            case .draft:
                editor
            case .carried:
                if editing { editor } else { Text(comment.body).textSelection(.enabled) }
                reply
            case .outdated:
                Text(comment.quote).font(.caption.monospaced()).foregroundStyle(.secondary).lineLimit(4)
                Text(comment.body).foregroundStyle(.secondary)
                reply
            case .sent, .resolved:
                Text(comment.body)
                reply
            }
        }
        .padding(8)
        .background(Color.primary.opacity(0.04), in: RoundedRectangle(cornerRadius: 6))
        .onAppear { text = comment.body }
        .onChange(of: comment.body) { _, body in text = body }
    }

    /// A comment on lines of the new side: a click puts them on screen in
    /// the diff (board #960). A removed line's or an outdated one's is text.
    @ViewBuilder private var lineLabel: some View {
        let label = Text(lines).font(.caption.monospacedDigit())
        if comment.side == "new", comment.status != .outdated {
            Button { model.focusLine(comment.startLine) } label: { label }
                .buttonStyle(.kitQuiet)
                .help("Show in the diff")
        } else {
            label.foregroundStyle(.secondary)
        }
    }

    private var lines: String {
        let range = comment.startLine == comment.endLine ? "\(comment.startLine)" : "\(comment.startLine)–\(comment.endLine)"
        return (comment.side == "old" ? "Removed line " : "Line ") + range
    }

    @ViewBuilder private var reply: some View {
        let text = model.agentReply(for: comment)
        if !text.isEmpty {
            Text("Agent: \(text)").font(.callout).foregroundStyle(.secondary)
        }
    }

    private var editor: some View {
        VStack(alignment: .trailing, spacing: 4) {
            TextEditor(text: $text)
                .font(.callout)
                .frame(minHeight: 44, maxHeight: 120)
                .scrollContentBackground(.hidden)
                .overlay(RoundedRectangle(cornerRadius: 4).strokeBorder(Color(nsColor: .separatorColor)))
            if text != comment.body {
                Button("Save") {
                    ComposedText.commit {
                        // A failure keeps the text and lands in lastError.
                        let body = text
                        Task { if (try? await model.editComment(id: comment.id, body: body)) != nil { editing = false } }
                    }
                }
                .disabled(text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
            }
        }
    }

    @ViewBuilder private var actions: some View {
        switch comment.status {
        case .draft:
            Button("Delete", role: .destructive) { Task { try? await model.deleteComment(id: comment.id) } }
        case .carried:
            Button(editing ? "Cancel" : "Edit") {
                editing.toggle()
                text = comment.body
            }
            Button("Resolve") { Task { try? await model.resolve(id: comment.id) } }
        case .outdated:
            Button("Resolve") { Task { try? await model.resolve(id: comment.id) } }
        case .sent, .resolved:
            EmptyView()
        }
    }
}
