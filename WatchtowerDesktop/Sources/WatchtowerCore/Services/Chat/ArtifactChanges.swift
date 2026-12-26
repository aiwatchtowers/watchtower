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
            let lines = Self.header(pair) + ArtifactDiff.lines(old: old, new: new)
            body = .lines(lines)
            kinds = lines.map(\.kind)
        }
        added = kinds.count { $0 == .added }
        removed = kinds.count { $0 == .removed }
    }

    /// What the panel shows above a message is compared too, apart from its text: To, Cc and Subject of an email, the
    /// channel of a Slack message (its link only where there is no channel). Where that stays and the Slack action still
    /// opens another place, one line says so: the panel names no thread and no link. Ends with an empty line.
    private static func header(_ pair: Pair) -> [ArtifactDiff.Line] {
        let (old, new) = (pair.old.asDraft, pair.new.asDraft)
        let (oldFields, newFields) = (ArtifactField.fields(of: old), ArtifactField.fields(of: new))
        func text(_ fields: [ArtifactField]) -> String { fields.map { "\($0.name): \($0.value)" }.joined(separator: "\n") }
        var lines = ArtifactDiff.lines(old: text(oldFields), new: text(newFields))
        if old.kind == "slack", new.kind == "slack", oldFields == newFields,
           ArtifactActions.slackTarget(meta: old.meta) != ArtifactActions.slackTarget(meta: new.meta) {
            lines.append(.init(kind: .added, text: "The place it opens in Slack changed"))
        }
        return lines.isEmpty ? [] : lines + [.init(kind: .same, text: "")]
    }
}
