import Foundation
import GRDB
import Observation

/// The artifacts of the chat on screen. It only reads (the engine is the one writer of these rows), always the whole
/// list, off the main actor; the latest read wins.
@MainActor
@Observable
package final class ChatArtifactListModel {
    /// nil until this chat's first read ended.
    package private(set) var rows: [ChatArtifactRow]?
    /// The message the chat stood on when `rows` were read: they are of the branch that has it. Nil when not told.
    package private(set) var leafID: Int64?
    /// Why the last read failed; the rows read before it stay.
    package private(set) var failure: String?

    package var count: Int? { rows?.count }

    @ObservationIgnored private var conversationID: Int64?
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private let read: @MainActor (Int64) async throws -> Listing

    private struct Listing: Sendable {
        let rows: [ChatArtifactRow]
        var leafID: Int64?
    }

    package init(read: @escaping @MainActor (Int64) async throws -> [ChatArtifactRow]) {
        self.read = { Listing(rows: try await read($0)) }
    }

    package init(db: any DatabaseReader) {
        read = { id in
            try await db.read {
                Listing(rows: try ChatArtifactQueries.currentList($0, conversationID: id),
                        leafID: try ChatArtifactQueries.activeLeaf($0, conversationID: id))
            }
        }
    }

    /// Reads the chat's list again; another chat starts without rows, the landing (nil) has none. Returns the read, for
    /// the tests to wait on.
    @discardableResult
    package func load(conversationID: Int64?) -> Task<Void, Never>? {
        generation += 1
        if conversationID != self.conversationID {
            self.conversationID = conversationID
            (rows, leafID, failure) = (nil, nil, nil)
        }
        guard let conversationID else { return nil }
        let generation = generation
        return Task { [weak self, read] in
            let result: Result<Listing, any Error>
            do { result = .success(try await read(conversationID)) } catch { result = .failure(error) }
            self?.finish(result, generation: generation)
        }
    }

    private func finish(_ result: Result<Listing, any Error>, generation: Int) {
        guard generation == self.generation else { return }
        switch result {
        case .success(let read):
            if rows != read.rows { rows = read.rows }
            if leafID != read.leafID { leafID = read.leafID }
            failure = nil
        case .failure(let error):
            failure = "Could not read the artifacts: \(error.localizedDescription)"
        }
    }
}
