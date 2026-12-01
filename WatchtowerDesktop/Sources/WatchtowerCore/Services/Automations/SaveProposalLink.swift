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

    /// What is at a recipe path now, read without following a link.
    package enum FileState: Equatable, Sendable {
        /// No file: what a new recipe expects.
        case absent
        /// A regular file and Go's `ContentHash` of its bytes (hex sha256).
        case regular(contentHash: String)
        /// A link, a folder or another non-regular file: never saved over.
        case notARegularFile
        /// Something is there but could not be read (the reason).
        case unreadable(String)
    }

    /// The `FileState` at `path`, from one open of it: `O_NOFOLLOW` (a link
    /// is refused, never followed), `O_NONBLOCK` (a FIFO cannot hang the
    /// read), then `fstat` and the bytes of that same descriptor, so what is
    /// checked is what is hashed. Blocking: call it off the main actor.
    nonisolated package static func fileState(atPath path: String) -> FileState {
        let fd = open(path, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC)
        guard fd >= 0 else {
            let code = errno
            switch code {
            case ENOENT, ENOTDIR: return .absent
            case ELOOP: return .notARegularFile
            default: return .unreadable(String(cString: strerror(code)))
            }
        }
        let handle = FileHandle(fileDescriptor: fd, closeOnDealloc: true)
        var info = stat()
        guard fstat(fd, &info) == 0 else { return .unreadable(String(cString: strerror(errno))) }
        guard info.st_mode & S_IFMT == S_IFREG else { return .notARegularFile }
        do {
            let data = try handle.readToEnd() ?? Data()
            return .regular(contentHash: SHA256.hash(data: data).map { String(format: "%02x", $0) }.joined())
        } catch {
            return .unreadable(error.localizedDescription)
        }
    }
}
