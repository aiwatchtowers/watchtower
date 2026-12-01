import CryptoKit
import Foundation

/// The `save_automation` proposal a draft was opened from (its **Open
/// Draft**, ask #1985): the editor's save of that draft goes to the
/// proposal's file, expects the file the proposal saw — refusing one changed
/// since — and then settles the proposal's row (`actions settle-draft`).
/// Lives only with the open draft: discarding the draft or quitting the app
/// leaves the row pending.
package struct SaveProposalLink: Equatable, Sendable {
    /// The proposal's `agent_actions` row.
    package let actionID: Int64
    /// The recipe file the proposal saves (absolute, canonical); "" when its
    /// args carry none.
    package let path: String
    /// The file's content hash pinned at propose; nil for a new recipe.
    package let existingContentHash: String?
    /// The recipe text the proposal saves: the draft is the proposal's only
    /// while it opened with this text.
    package let recipeText: String

    package init(actionID: Int64, path: String, existingContentHash: String?, recipeText: String) {
        self.actionID = actionID
        self.path = path
        self.existingContentHash = existingContentHash
        self.recipeText = recipeText
    }

    /// `save --expect-content-hash`: the pinned hash, "" (the file must not
    /// exist) for a new recipe.
    package var expectedContentHash: String { existingContentHash ?? "" }

    /// The path the draft's save writes; nil without one.
    package var savePath: String? { path.isEmpty ? nil : path }

    /// The slug of `path` ("digest" for ".../digest.md"); nil without a path.
    package var slug: String? {
        guard let savePath else { return nil }
        return ((savePath as NSString).lastPathComponent as NSString).deletingPathExtension
    }

    /// Go's `ContentHash` of the file at `path` now (hex sha256 of its
    /// bytes); nil when there is no file. A file that cannot be read hashes
    /// to a value no pinned hash equals, so the save is refused.
    nonisolated package static func fileContentHash(atPath path: String) -> String? {
        guard FileManager.default.fileExists(atPath: path) else { return nil }
        guard let data = FileManager.default.contents(atPath: path) else { return "unreadable" }
        return SHA256.hash(data: data).map { String(format: "%02x", $0) }.joined()
    }
}
