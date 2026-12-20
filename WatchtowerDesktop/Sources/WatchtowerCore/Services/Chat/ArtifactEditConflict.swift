/// What happened to the artifact while the owner edited it: the line that stands in the place of Save.
package enum ArtifactEditConflict: Equatable {
    /// A version came after the edit began; the number is the newest one's.
    case newVersion(Int)
    /// The version the edit began from has another text now (one answer's later edit writes into its own version).
    case changedInPlace(Int)

    /// The version "See v5" opens.
    package var version: Int {
        switch self {
        case .newVersion(let version), .changedInPlace(let version): version
        }
    }

    package var message: String {
        switch self {
        case .newVersion(let version): "v\(version) appeared while you were editing"
        case .changedInPlace(let version): "v\(version) was changed while you were editing"
        }
    }
}

/// The version an open edit began from.
struct ArtifactEditBase {
    /// The row's id; nil after the owner's own save until a read finds the version it stored.
    var id: Int64?
    let version: Int
    /// The text the editor opened with, or the owner's last saved one.
    let content: String
    /// The row's text as last known to this edit: another one means the row changed under it.
    var storedContent: String?
    /// The key's highest version on any branch when the edit began: a higher one came later.
    let highestVersion: Int
}

/// A save that ended in an error: what was sent, and the key's highest version known then.
struct UnconfirmedSave {
    let content: String
    let after: Int
}
