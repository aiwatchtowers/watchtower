import Foundation
import Observation

/// The window over `watchtower ai local sent`: each call that went to Claude
/// or Codex because the local model was missing. Times and names only; the
/// text itself is kept nowhere.
@MainActor
@Observable
package final class LocalSentList: Identifiable {
    package struct Item: Decodable, Equatable, Sendable {
        let at: Date
        let tag: String
        let sources: [String]
        let provider: String

        package var time: String { TimeFormatting.shortDateTime(from: at) }
        /// The Usage screen's name of the work; a tag it does not know shows
        /// as itself.
        package var work: String { LLMPurposeNames.display(purpose: tag).name }
        package var sourceNames: String {
            sources.map { LocalOnlySettings.Source(rawValue: $0)?.name ?? $0 }.joined(separator: ", ")
        }
        @MainActor package var providerName: String { ProviderConnection.name(provider) }
    }

    private struct Answer: Decodable {
        let items: [Item]
    }

    /// Newest first; nil until the list was read.
    package private(set) var items: [Item]?
    /// The last read failed. Stays while it is tried again.
    package private(set) var isUnreadable = false
    package private(set) var isLoading = false
    @ObservationIgnored private let read: @MainActor () async throws -> Data

    package init(read: @escaping @MainActor () async throws -> Data) {
        self.read = read
    }

    package func load() async {
        guard !isLoading else { return }
        isLoading = true
        defer { isLoading = false }
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        do {
            items = try decoder.decode(Answer.self, from: try await read()).items
            isUnreadable = false
        } catch {
            isUnreadable = !Task.isCancelled // cancelled: the window closed
        }
    }
}
