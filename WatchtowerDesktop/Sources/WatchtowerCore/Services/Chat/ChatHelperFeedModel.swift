import ChatWire
import Foundation
import Observation

/// One open helper's feed (spec 2026-12-19-chat-finish §6): its pages joined into one, read again when the helper's
/// `rev` changes. One request at a time; the last `rev` asked for wins. A failed read keeps the events already here.
@MainActor
@Observable
package final class ChatHelperFeedModel {
    package let conversationID: Int64
    package let helperID: Int64
    /// The helper as read so far, its events by `seq`; nil before the first page.
    package private(set) var page: ChatHelperPage?
    /// The last read failed: the feed offers Retry.
    package private(set) var loadFailed = false

    @ObservationIgnored private let load: (Int64) async throws -> ChatHelperPage
    /// The `rev` the feed shows last, and the one the events here were read for.
    @ObservationIgnored private var wantedRev: String?
    @ObservationIgnored private var readRev: String?
    @ObservationIgnored private var reading: Task<Void, Never>?
    @ObservationIgnored private var isClosed = false

    /// `load`: the page after this `seq`; -1 reads from the first event.
    package init(conversationID: Int64, helperID: Int64, load: @escaping (Int64) async throws -> ChatHelperPage) {
        self.conversationID = conversationID
        self.helperID = helperID
        self.load = load
    }

    /// "12 events not shown": past its limit a helper's events are counted, not kept.
    package var droppedLine: String? {
        guard let dropped = page?.dropped, dropped > 0 else { return nil }
        return dropped == 1 ? "1 event not shown" : "\(dropped) events not shown"
    }

    /// A step of the working helper waits for the owner's approval; its card is in the chat.
    package var isWaitingForApproval: Bool {
        guard let page, page.status == "running" else { return false }
        return page.events.contains { $0.isWaiting && $0.endedAt == nil }
    }

    /// Reads what changed up to `rev`; nothing when it is read already. Returns once no read runs.
    package func refresh(rev: String) async {
        guard !isClosed else { return }
        wantedRev = rev
        if let reading { return await reading.value }
        guard readRev != rev else { return }
        let task = Task { await self.readUntilCurrent() }
        reading = task
        await task.value
    }

    /// Retry after a failed read.
    package func retry() async {
        guard let wantedRev else { return }
        await refresh(rev: wantedRev)
    }

    /// The helper is off the screen: a late answer changes nothing.
    package func close() {
        isClosed = true
        reading?.cancel()
    }

    private func readUntilCurrent() async {
        defer { reading = nil }
        while !isClosed, let rev = wantedRev, rev != readRev {
            do {
                try await read()
                guard !isClosed else { return }
                readRev = rev
                loadFailed = false
            } catch {
                guard !isClosed else { return }
                loadFailed = true
                // A newer `rev` came meanwhile: that read is tried, this one is not repeated by itself.
                if wantedRev == rev { return }
            }
        }
    }

    /// Every page from the lowest event that can still change. While `hasMore`, on from `nextSeq`, never from the
    /// unsettled step again: one on the first page would ask for that page forever.
    private func read() async throws {
        var after = firstSeqToRead
        while true {
            let next = try await load(after)
            guard !isClosed else { return }
            merge(next)
            guard next.hasMore, next.nextSeq > after else { return }
            after = next.nextSeq
        }
    }

    private var firstSeqToRead: Int64 {
        guard let page else { return -1 }
        let unsettled = page.events.first { $0.kind == "tool" && ($0.ok == nil || $0.name.isEmpty) }
        return min(unsettled.map { $0.seq - 1 } ?? page.nextSeq, page.nextSeq)
    }

    private func merge(_ next: ChatHelperPage) {
        var events = Dictionary((page?.events ?? []).map { ($0.seq, $0) }) { _, newer in newer }
        for event in next.events { events[event.seq] = event }
        page = ChatHelperPage(task: next.task, status: next.status, result: next.result, error: next.error, dropped: next.dropped,
                              events: events.values.sorted { $0.seq < $1.seq }, nextSeq: next.nextSeq, hasMore: next.hasMore)
    }
}

/// A helper's page as chat messages, so its feed is drawn by the chat's own rows: the task as the owner's bubble, then
/// its texts, each with the steps after it, in the order they happened, then the result when the last text does not say it. Pure.
package enum ChatHelperTranscript {
    private static let taskID: Int64 = -1
    private static let resultID = Int64.max

    package static func messages(_ page: ChatHelperPage, startedAt: Date) -> [ChatFeed.Message] {
        var messages: [ChatFeed.Message] = []
        if !page.task.isEmpty {
            messages.append(.init(id: taskID, role: "user", text: page.task, createdAt: startedAt))
        }
        // A text and the steps after it are one answer, the order a message draws them in.
        var group: [ChatHelperPage.Event] = []
        func closeGroup(isLast: Bool = false) {
            guard let first = group.first else { return }
            // Being written: the last one, and one with a step still open (steps can run at once). A step left open in a
            // helper that ended never finished: the final status draws it so.
            let isOpen = page.status == "running" && (isLast || group.contains { $0.kind == "tool" && $0.ok == nil })
            messages.append(.init(id: first.seq, role: "assistant", text: first.kind == "tool" ? "" : first.text,
                                  status: isOpen ? "pending" : "complete", createdAt: first.startedAt,
                                  steps: group.filter { $0.kind == "tool" }.map(step)))
            group = []
        }
        for event in page.events {
            if event.kind != "tool" {
                guard !event.text.isEmpty else { continue }
                closeGroup()
            }
            group.append(event)
        }
        closeGroup(isLast: true)
        let result = trimmed(page.result)
        let said = trimmed(page.events.last { $0.kind != "tool" && !$0.text.isEmpty }?.text ?? "")
        if !result.isEmpty, result != said {
            messages.append(.init(id: resultID, role: "assistant", text: page.result, createdAt: startedAt))
        }
        return messages
    }

    private static func step(_ event: ChatHelperPage.Event) -> ChatFeed.Step {
        // No result but an end: the call was closed without one.
        let ended: ChatFeed.Step.Outcome = event.ok == true ? .succeeded : .failed
        return .init(name: event.name, outcome: event.ok == nil ? .running : ended, summary: event.summary, sources: event.sources,
                     startedAt: event.startedAt, endedAt: event.endedAt, argsJSON: event.argsJSON,
                     isWaiting: event.isWaiting)
    }

    private static func trimmed(_ text: String) -> String { text.trimmingCharacters(in: .whitespacesAndNewlines) }
}
