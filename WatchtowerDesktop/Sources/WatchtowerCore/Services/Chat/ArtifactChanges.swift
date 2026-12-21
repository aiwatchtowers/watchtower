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
            let lines = ArtifactDiff.lines(old: Self.text(pair.old), new: Self.text(pair.new))
            body = .lines(lines)
            kinds = lines.map(\.kind)
        }
        added = kinds.count { $0 == .added }
        removed = kinds.count { $0 == .removed }
    }

    /// An email's To, Cc and Subject are compared with its text.
    private static func text(_ artifact: ChatArtifact) -> String {
        artifact.kind == "email" ? ArtifactActions.exportFile(for: artifact.asDraft).contents : artifact.content
    }
}
