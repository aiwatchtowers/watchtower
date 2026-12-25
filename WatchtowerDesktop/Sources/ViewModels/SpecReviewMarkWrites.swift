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
        /// The finding's text, for a retry after a re-run dropped the finding.
        let about: String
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
    @ObservationIgnored private var activities: [Int64: Int] = [:]
    /// The ask's `activity` at which the last write of an item failed; gone once a later one is stored.
    @ObservationIgnored private var failures: [Item: Int] = [:]
    /// Called when a write of the ask's marks ended or its comments were dropped.
    @ObservationIgnored var onSettled: ((Int64) -> Void)?

    /// Grows whenever a write of the ask's marks begins or ends: marks read at another value may be out of date.
    func activity(askID: Int64) -> Int { activities[askID] ?? 0 }

    func comment(askID: Int64, key: String) -> Kept? { kept[Item(askID: askID, key: key)] }

    /// The items of the ask whose comment could not be stored, sorted.
    func failedKeys(askID: Int64) -> [String] {
        kept.filter { $0.key.askID == askID && $0.value.error != nil }.map(\.key.key).sorted()
    }

    func holdsComment(askID: Int64) -> Bool { kept.keys.contains { $0.askID == askID } }

    /// The last write of one of the ask's marks failed.
    func holdsFailure(askID: Int64) -> Bool { failures.keys.contains { $0.askID == askID } }

    func isWriting(askID: Int64) -> Bool { running.keys.contains { $0.askID == askID } }

    /// Starts a write of the item's mark; `comment` is the owner's text in it, kept from now until this write
    /// succeeds or a later comment takes its place, `about` the finding's text. The writes of one item run one after
    /// another, so the last one started has the last word. `write` returns why it failed, nil once stored. The task's
    /// value: stored or not.
    @discardableResult
    func start(
        askID: Int64, key: String, comment: String = "", about: String = "", write: @escaping @MainActor () async -> String?
    ) -> Task<Bool, Never> {
        let item = Item(askID: askID, key: key)
        lastWrite += 1
        let id = lastWrite
        activities[askID, default: 0] += 1
        if !comment.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            kept[item] = Kept(write: id, text: comment, about: about)
        }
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
        activities[item.askID, default: 0] += 1
        failures[item] = error == nil ? nil : activity(askID: item.askID)
        if kept[item]?.write == write {
            if let error { kept[item]?.error = error } else { kept[item] = nil }
        }
        onSettled?(item.askID)
    }

    /// Returns once no write of the ask's marks runs, those started meanwhile included; false when an item's last
    /// write failed after `start` (an `activity`), also while another one was awaited.
    @discardableResult
    func finishWriting(askID: Int64, since start: Int = 0) async -> Bool {
        while let write = running.first(where: { $0.key.askID == askID })?.value { _ = await write.task.value }
        return !failures.contains { $0.key.askID == askID && $0.value > start }
    }

    /// The owner edits a comment that could not be stored.
    func edit(askID: Int64, key: String, text: String) {
        let item = Item(askID: askID, key: key)
        guard kept[item]?.error != nil, kept[item]?.text != text else { return }
        kept[item]?.text = text
    }

    /// The owner dropped the comment. A write that still carries it keeps nothing when it fails.
    func discard(askID: Int64, key: String) {
        let item = Item(askID: askID, key: key)
        failures[item] = nil
        kept[item] = nil
        onSettled?(askID)
    }

    /// The ask closed and the owner dropped the comments that could not be stored. One still being written stays: it
    /// may join them.
    func discardFailed(askID: Int64) {
        for key in failedKeys(askID: askID) { discard(askID: askID, key: key) }
    }

    /// The ask is answered.
    func discard(askID: Int64) {
        kept = kept.filter { $0.key.askID != askID }
        failures = failures.filter { $0.key.askID != askID }
        onSettled?(askID)
    }
}
