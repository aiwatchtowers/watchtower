import Foundation
import Observation

/// The writes of review marks, and the owner's comments they carry, by ask and item. Held by `OwnerAsksViewModel`
/// for the app's life: paging the drawer makes a new `SpecReviewModel`, an answer may come from outside the drawer,
/// and neither may lose a comment whose write is under way or failed.
@MainActor @Observable
final class SpecReviewMarkWrites {
    /// A comment that is in no stored mark yet.
    struct Kept: Equatable {
        /// The write that carries it: only that one's failure is about these words.
        fileprivate let write: Int
        fileprivate(set) var text: String
        /// Why the write failed; nil while it runs.
        fileprivate(set) var error: String?
    }

    private struct Item: Hashable {
        let askID: Int64
        let key: String
    }

    private var kept: [Item: Kept] = [:]
    @ObservationIgnored private var running: [Item: (write: Int, task: Task<Bool, Never>)] = [:]
    @ObservationIgnored private var lastWrite = 0
    /// The last write started for each ask: an answer that read the marks before it reads them again.
    @ObservationIgnored private(set) var lastWrites: [Int64: Int] = [:]

    func comment(askID: Int64, key: String) -> Kept? { kept[Item(askID: askID, key: key)] }

    /// The items of the ask whose comment could not be stored, sorted.
    func failedKeys(askID: Int64) -> [String] {
        kept.filter { $0.key.askID == askID && $0.value.error != nil }.map(\.key.key).sorted()
    }

    func holdsComment(askID: Int64) -> Bool { kept.keys.contains { $0.askID == askID } }

    func isWriting(askID: Int64) -> Bool { running.keys.contains { $0.askID == askID } }

    /// Starts a write of the item's mark; `comment` is the owner's text in it, kept from now until a write of the item
    /// succeeds. The writes of one item run one after another, so the last one started has the last word. `write`
    /// returns why it failed, nil once stored. The task's value: stored or not.
    @discardableResult
    func start(askID: Int64, key: String, comment: String = "", write: @escaping @MainActor () async -> String?) -> Task<Bool, Never> {
        let item = Item(askID: askID, key: key)
        lastWrite += 1
        let id = lastWrite
        lastWrites[askID] = id
        if !comment.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { kept[item] = Kept(write: id, text: comment) }
        let before = running[item]?.task
        let task = Task {
            _ = await before?.value
            let error = await write()
            finish(item, write: id, error: error)
            return error == nil
        }
        running[item] = (id, task)
        return task
    }

    private func finish(_ item: Item, write: Int, error: String?) {
        if running[item]?.write == write { running[item] = nil }
        guard let comment = kept[item] else { return }
        if let error {
            if comment.write == write { kept[item]?.error = error }
        } else if comment.write <= write {
            kept[item] = nil
        }
    }

    /// Returns once no write of the ask's marks runs, those started meanwhile included; false when the last one of
    /// an item failed.
    @discardableResult
    func finishWriting(askID: Int64) async -> Bool {
        var stored: [String: Bool] = [:]
        while let (item, write) = running.first(where: { $0.key.askID == askID }) { stored[item.key] = await write.task.value }
        return !stored.values.contains(false)
    }

    /// The owner edits a comment that could not be stored.
    func edit(askID: Int64, key: String, text: String) {
        let item = Item(askID: askID, key: key)
        guard kept[item]?.error != nil, kept[item]?.text != text else { return }
        kept[item]?.text = text
    }

    /// The owner dropped the comment. A write that still carries it keeps nothing when it fails.
    func discard(askID: Int64, key: String) { kept[Item(askID: askID, key: key)] = nil }

    /// The ask is answered.
    func discard(askID: Int64) { kept = kept.filter { $0.key.askID != askID } }
}
