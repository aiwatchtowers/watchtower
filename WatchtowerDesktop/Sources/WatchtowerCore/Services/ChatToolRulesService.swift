import Foundation

/// One "Allow always" rule for a chat's built-in tool, as
/// `watchtower chat-rules list --json` prints it (cmd/chat_rules.go,
/// `db.ChatToolRule`).
package struct ChatToolRule: Decodable, Equatable, Identifiable, Sendable {
    package let id: Int64
    /// `Bash`, `Edit`, `Read` or `WebFetch` (the table's CHECK).
    package let tool: String
    package let pattern: String
    /// RFC 3339, UTC.
    package let createdAt: String

    enum CodingKeys: String, CodingKey {
        case id, tool, pattern
        case createdAt = "created_at"
    }

    package init(id: Int64, tool: String, pattern: String, createdAt: String) {
        self.id = id
        self.tool = tool
        self.pattern = pattern
        self.createdAt = createdAt
    }

    /// The row's kind word (mockup §4): Command, Edits, Reads, Web. A tool
    /// this build does not know shows as its own name.
    package var kindLabel: String {
        switch tool {
        case "Bash": "Command"
        case "Edit": "Edits"
        case "Read": "Reads"
        case "WebFetch": "Web"
        default: tool
        }
    }

    /// "Dec 3" (the owner's locale); empty when the stamp does not parse.
    package func createdLabel(timeZone: TimeZone = .current) -> String {
        guard let date = ISO8601DateFormatter().date(from: createdAt) else { return "" }
        let formatter = DateFormatter()
        formatter.timeZone = timeZone
        formatter.setLocalizedDateFormatFromTemplate("MMMd")
        return formatter.string(from: date)
    }
}

/// Reads and removes the owner's Allow always rules through the CLI; the
/// Desktop never opens the table. Other writers of the table: the chat
/// card's Allow always (`actions approve --always`, and the phone's
/// chat_action_answer) adds rules; another window's Remove, or
/// `chat-rules remove` in a terminal, deletes them. The CLI makes a remove of
/// an already-gone rule a success, so a race ends with the rule absent.
package struct ChatToolRulesService {
    private let runner: (any CLIRunnerProtocol)?

    /// `runner` nil = the watchtower binary was not found.
    package init(runner: (any CLIRunnerProtocol)?) {
        self.runner = runner
    }

    package func list() async throws -> [ChatToolRule] {
        struct Reply: Decodable { let rules: [ChatToolRule] }
        let data = try await resolved().run(args: ["chat-rules", "list", "--json"])
        return try JSONDecoder().decode(Reply.self, from: data).rules
    }

    package func remove(id: Int64) async throws {
        _ = try await resolved().run(args: ["chat-rules", "remove", String(id)])
    }

    private func resolved() throws -> any CLIRunnerProtocol {
        guard let runner else { throw CLIRunnerError.binaryNotFound }
        return runner
    }
}

/// Settings → Profile → "Allowed without asking": the list, and a Remove per
/// row. The list is as of the last read: it reads on appear and after every
/// Remove, so a rule another window removed, or a card's Allow always added,
/// shows up at the next read; a Remove of a rule that is already gone ends
/// the same way (the row disappears).
@MainActor
@Observable
package final class ChatToolRulesModel {
    package private(set) var rules: [ChatToolRule] = []
    package private(set) var isLoading = false
    /// True once a read has finished: "Nothing yet" shows only then, after a
    /// successful empty read, never before the first answer.
    package private(set) var hasLoaded = false
    /// The list could not be read (CLI missing or failed): shown in place of
    /// the list; the rows from the last good read stay hidden meanwhile.
    package private(set) var loadError: String?
    /// A failed Remove, by rule id: shown on that row beside a Retry button.
    package func removeError(for id: Int64) -> String? { removeFailures[id]?.message }
    package var removeErrors: [Int64: String] { removeFailures.mapValues(\.message) }
    package private(set) var removing: Set<Int64> = []
    private var removeFailures: [Int64: (message: String, generation: Int)] = [:]
    private let service: ChatToolRulesService
    /// Counts reads: only the latest read writes the list, so a slow older
    /// one can never bring back a removed rule or clear a newer result.
    private var generation = 0

    package init(service: ChatToolRulesService) {
        self.service = service
    }

    package func load() async {
        generation += 1
        let mine = generation
        isLoading = true
        let result: Result<[ChatToolRule], Error>
        do { result = .success(try await service.list()) } catch { result = .failure(error) }
        guard mine == generation else { return }
        isLoading = false
        hasLoaded = true
        switch result {
        case let .success(list):
            rules = list
            loadError = nil
            // A failure recorded before this read began is stale for a rule
            // it re-lists; one recorded during the read stays.
            let live = Set(list.map(\.id))
            removeFailures = removeFailures.filter { live.contains($0.key) && $0.value.generation >= mine }
        case let .failure(error):
            rules = []
            loadError = error.localizedDescription
        }
    }

    package func remove(_ rule: ChatToolRule) async {
        guard !removing.contains(rule.id) else { return }
        removing.insert(rule.id)
        removeFailures[rule.id] = nil
        defer { removing.remove(rule.id) }
        do {
            try await service.remove(id: rule.id)
        } catch {
            removeFailures[rule.id] = (error.localizedDescription, generation)
            return
        }
        await load()
    }
}
