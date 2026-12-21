import Foundation
import WatchtowerChatText

/// What the panel's change view shows: one version of an artifact against the one before it on the visible branch.
package struct ArtifactChanges: Equatable, Sendable {
    package enum Body: Equatable, Sendable {
        case lines([ArtifactDiff.Line])
        /// `widths`: the characters each column needs.
        case rows([ArtifactDiff.Row], widths: [Int])
    }

    package let oldVersion: Int
    package let body: Body
    package let added: Int
    package let removed: Int

    package var isEmpty: Bool { added == 0 && removed == 0 }

    /// The two versions to compare, as the panel has read them.
    package struct Pair: Equatable, Sendable {
        package let old: ChatArtifact
        package let new: ChatArtifact
    }

    package init(_ pair: Pair) {
        oldVersion = pair.old.version
        let (old, new) = (pair.old.content, pair.new.content)
        let kinds: [ArtifactDiff.Line.Kind]
        if pair.old.kind == "table", pair.new.kind == "table", ArtifactDiff.isTable(old), ArtifactDiff.isTable(new) {
            let rows = ArtifactDiff.table(oldCSV: old, newCSV: new)
            var widths = [Int](repeating: 0, count: rows.map(\.cells.count).max() ?? 0)
            for row in rows {
                for (column, cell) in row.cells.enumerated() { widths[column] = max(widths[column], cell.text.count) }
            }
            body = .rows(rows, widths: widths)
            kinds = rows.map(\.kind)
        } else {
            let lines = ArtifactDiff.lines(old: Self.text(pair.old), new: Self.text(pair.new, after: pair.old))
            body = .lines(lines)
            kinds = lines.map(\.kind)
        }
        added = kinds.count { $0 == .added }
        removed = kinds.count { $0 == .removed }
    }

    /// What the panel shows above a message is compared with its text: To, Cc and Subject of an email, the channel of a
    /// Slack message (its link only where there is no channel). The panel names no thread, so a reply is told in words.
    private static func text(_ artifact: ChatArtifact, after previous: ChatArtifact? = nil) -> String {
        let draft = artifact.asDraft
        var header = ArtifactField.fields(of: draft).map { "\($0.name): \($0.value)" }
        if draft.kind == "slack", let thread = draft.meta["thread_ts"], !thread.isEmpty {
            let before = previous?.asDraft.meta["thread_ts"] ?? ""
            header.append(before.isEmpty || before == thread ? "Reply in a thread" : "Reply in another thread")
        }
        return header.isEmpty ? draft.content : header.joined(separator: "\n") + "\n\n" + draft.content
    }
}
