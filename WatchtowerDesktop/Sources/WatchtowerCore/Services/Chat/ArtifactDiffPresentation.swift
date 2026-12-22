import Foundation

/// The words of an artifact's change view.
package enum ArtifactDiffPresentation {
    package static func summary(_ changes: ArtifactChanges) -> String {
        guard !changes.isEmpty else { return "No lines changed since v\(changes.oldVersion)" }
        return "Changes from v\(changes.oldVersion): +\(changes.added) −\(changes.removed)"
    }

    package static func sign(_ kind: ArtifactDiff.Line.Kind) -> String {
        switch kind {
        case .same: " "
        case .added: "+"
        case .removed: "−"
        }
    }

    package static func spoken(_ kind: ArtifactDiff.Line.Kind, _ text: String) -> String {
        let text = text.isEmpty ? "empty line" : text
        return switch kind {
        case .same: text
        case .added: "Added: \(text)"
        case .removed: "Removed: \(text)"
        }
    }

    /// The line cut into its changed and unchanged words.
    package static func runs(_ line: ArtifactDiff.Line) -> [(text: String, isChanged: Bool)] {
        let characters = Array(line.text)
        var runs: [(text: String, isChanged: Bool)] = []
        var end = 0
        for range in line.changed {
            if end < range.lowerBound { runs.append((String(characters[end..<range.lowerBound]), false)) }
            runs.append((String(characters[range]), true))
            end = range.upperBound
        }
        if end < characters.count { runs.append((String(characters[end...]), false)) }
        return runs
    }
}
