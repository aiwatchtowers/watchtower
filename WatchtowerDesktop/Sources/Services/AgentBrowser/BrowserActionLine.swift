import Foundation

/// The actions of one browser in the order they came. One that gives up its turn
/// in the queue waits beside it, and those that came later do not act before it.
///
/// It gives up its turn because the owner took the wheel, or because an earlier one
/// came back into the queue behind it. Then it queues again behind that one, so
/// each time brings the queue nearer to the order of the line, and it ends.
@MainActor
final class BrowserActionLine {
    private var places: [(id: UUID, isQueued: Bool)] = []
    private var waiting: [UUID: CheckedContinuation<Void, Never>] = [:]
    private var isClosed = false

    func join() -> UUID {
        let id = UUID()
        places.append((id, false))
        return id
    }

    /// It has a place in the queue, or had to give it up.
    func set(_ id: UUID, isQueued: Bool) {
        guard let index = places.firstIndex(where: { $0.id == id }) else { return }
        places[index].isQueued = isQueued
        wake()
    }

    /// At its turn in the queue: true, and out of the line, when every one that came
    /// before has run or is gone.
    func takeTurn(_ id: UUID) -> Bool {
        guard places.first?.id == id else { return false }
        leave(id)
        return true
    }

    func leave(_ id: UUID) {
        places.removeAll { $0.id == id }
        wake()
    }

    /// The browser closed: nobody waits any more.
    func close() {
        isClosed = true
        wake()
    }

    /// Whether one that came before still has no place in the queue.
    private func isHeldUp(_ id: UUID) -> Bool { places.prefix { $0.id != id }.contains { !$0.isQueued } }

    /// Returns once nobody holds `id` up; false at `end`, when its client left, and
    /// when the browser closed.
    func waitForThoseBefore(_ id: UUID, until end: ContinuousClock.Instant) async -> Bool {
        guard isHeldUp(id) else { return true }
        let timer = Task { [weak self] in
            guard (try? await Task.sleep(until: end, clock: .continuous)) != nil else { return }
            self?.wake()
        }
        defer { timer.cancel() }
        return await withTaskCancellationHandler {
            while isHeldUp(id) {
                if isClosed || Task.isCancelled || ContinuousClock.now >= end { return false }
                await withCheckedContinuation { waiting[id] = $0 }
            }
            return true
        } onCancel: {
            Task { @MainActor in self.wake() }
        }
    }

    private func wake() {
        let all = waiting.values
        waiting = [:]
        all.forEach { $0.resume() }
    }
}
