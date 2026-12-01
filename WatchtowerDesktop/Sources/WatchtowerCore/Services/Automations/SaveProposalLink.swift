import Foundation

/// The `save_automation` proposal a draft was opened from (its **Open
/// Draft**, ask #1985): the editor's save of that draft expects the file the
/// proposal saw — refusing one changed since — and then settles the
/// proposal's row (`actions settle-draft`). Lives only with the open draft:
/// discarding the draft or quitting the app leaves the row pending.
package struct SaveProposalLink: Equatable, Sendable {
    /// The proposal's `agent_actions` row.
    package let actionID: Int64
    /// The recipe file the proposal saves (absolute); "" when its args carry none.
    package let path: String
    /// The file's content hash pinned at propose; nil for a new recipe.
    package let existingContentHash: String?

    package init(actionID: Int64, path: String, existingContentHash: String?) {
        self.actionID = actionID
        self.path = path
        self.existingContentHash = existingContentHash
    }

    /// `save --expect-content-hash`: the pinned hash, "" (the file must not
    /// exist) for a new recipe.
    package var expectedContentHash: String { existingContentHash ?? "" }

    /// The slug of `path` ("digest" for ".../digest.md"); nil without a path.
    package var slug: String? {
        guard !path.isEmpty else { return nil }
        return ((path as NSString).lastPathComponent as NSString).deletingPathExtension
    }
}
