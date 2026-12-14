import Foundation

/// The saves of one Watchman field from the tap until the record shows them, oldest first. They settle by the
/// live-link overlay rule (`docs/features/live-link.md`, R5): an applied save gives way once the record shows it, once
/// the record was seen at another value than at the tap (also before the echo), or at its time limit. The newest is
/// drawn and the oldest is judged, so a record of an earlier save never counts against a later one.
struct WatchmanFieldSaves<Value: Equatable> {
    private struct Save {
        let id: String
        let value: Value
        /// The record's value at the tap; nil until the first record.
        var atTap: Value?
        var moved = false
        /// Set once the save is applied.
        var limit: Date?
    }

    private var saves: [Save] = []

    var latest: Value? { saves.last?.value }
    var hasApplied: Bool { saves.contains { $0.limit != nil } }
    /// When the oldest save gives way by itself; nil while it is not applied.
    var nextLimit: Date? { saves.first?.limit }

    mutating func add(id: String, value: Value, recorded: Value?) {
        saves.append(Save(id: id, value: value, atTap: recorded))
    }

    mutating func drop(id: String) {
        saves.removeAll { $0.id == id }
    }

    mutating func markApplied(id: String, limit: Date) {
        for index in saves.indices where saves[index].id == id {
            saves[index].limit = limit
        }
    }

    mutating func settle(recorded: Value, now: Date) {
        while !saves.isEmpty {
            if let atTap = saves[0].atTap {
                saves[0].moved = saves[0].moved || recorded != atTap
            } else {
                saves[0].atTap = recorded
            }
            let oldest = saves[0]
            guard let limit = oldest.limit, oldest.moved || recorded == oldest.value || now >= limit else { return }
            saves.removeFirst()
            // The removed save's own record is a new start for every later one; any other value counts against them too.
            if recorded == oldest.value {
                for index in saves.indices { saves[index].atTap = recorded }
            }
        }
    }
}
