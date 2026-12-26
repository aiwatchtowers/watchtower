import Foundation

/// The owner's assistant connectors as `watchtower chat connectors --json`
/// prints them (#737, spec D2; harness modules Task 10): the list the main
/// chat's session last wrote, which Go alone reads and writes. Pinned by
/// Go's golden `cmd/testdata/chat_connectors.golden.json`. Keys this type does not
/// know are ignored, and a status other than the five it knows reads as
/// `failed`, as Go writes it.
package struct AssistantConnectorsList: Decodable, Equatable, Sendable {
    package enum Status: String, Sendable {
        case connected
        case needsAuth = "needs-auth"
        case failed
        case pending
        case disabled
    }

    package struct Tool: Decodable, Equatable, Sendable {
        package let name: String
        /// True only when the connector declares the hint; absent reads false.
        package let readOnly: Bool
        package let destructive: Bool

        package init(name: String, readOnly: Bool = false, destructive: Bool = false) {
            self.name = name
            self.readOnly = readOnly
            self.destructive = destructive
        }

        private enum CodingKeys: String, CodingKey {
            case name
            case readOnly = "read_only"
            case destructive
        }

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            name = try c.decode(String.self, forKey: .name)
            readOnly = try c.decodeIfPresent(Bool.self, forKey: .readOnly) ?? false
            destructive = try c.decodeIfPresent(Bool.self, forKey: .destructive) ?? false
        }
    }

    package struct Server: Decodable, Equatable, Sendable, Identifiable {
        package var id: String { name }
        /// The display name without the server prefix — the spelling the
        /// disabled-connectors switch holds.
        package let name: String
        package let status: Status
        package let tools: [Tool]

        package init(name: String, status: Status, tools: [Tool] = []) {
            self.name = name
            self.status = status
            self.tools = tools
        }

        private enum CodingKeys: String, CodingKey { case name, status, tools }

        package init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            name = try c.decode(String.self, forKey: .name)
            status = Status(rawValue: try c.decode(String.self, forKey: .status)) ?? .failed
            tools = try c.decodeIfPresent([Tool].self, forKey: .tools) ?? []
        }
    }

    package let updatedAt: Date
    /// False: the connectors are off for the main chat, for `unavailableReason`.
    package let available: Bool
    package let unavailableReason: String
    package let servers: [Server]

    package init(updatedAt: Date, available: Bool, unavailableReason: String = "", servers: [Server]) {
        self.updatedAt = updatedAt
        self.available = available
        self.unavailableReason = unavailableReason
        self.servers = servers
    }

    private enum CodingKeys: String, CodingKey {
        case updatedAt = "updated_at"
        case available
        case unavailableReason = "unavailable_reason"
        case servers
    }

    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let stamp = try c.decode(String.self, forKey: .updatedAt)
        guard let date = ISO8601DateFormatter().date(from: stamp) else {
            throw DecodingError.dataCorruptedError(forKey: .updatedAt, in: c,
                                                   debugDescription: "not an RFC 3339 time: \(stamp)")
        }
        updatedAt = date
        available = try c.decode(Bool.self, forKey: .available)
        unavailableReason = try c.decodeIfPresent(String.self, forKey: .unavailableReason) ?? ""
        servers = try c.decodeIfPresent([Server].self, forKey: .servers) ?? []
    }

    /// The CLI's answer; nil when the chat has listed no connectors yet
    /// (`listed` false; from an older CLI without `listed`, Go's zero
    /// `updated_at`). An answer that can't be decoded throws — it is not
    /// "no list".
    package static func decode(_ data: Data) throws -> Self? {
        do {
            guard try JSONDecoder().decode(Listed.self, from: data).isListed else { return nil }
            return try JSONDecoder().decode(Self.self, from: data)
        } catch let error as DecodingError {
            throw AssistantConnectorsReadError(message: "the list is not in the expected shape: \(error.detail)")
        }
    }

    /// `listed`; from an older CLI without it, a non-zero `updated_at`
    /// (then required).
    private struct Listed: Decodable {
        let isListed: Bool

        private enum CodingKeys: String, CodingKey {
            case listed
            case updatedAt = "updated_at"
        }

        /// Go's zero `time.Time`, as an older CLI printed "no file yet".
        private static let goZeroTime = "0001-01-01T00:00:00Z"

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            if c.contains(.listed) {
                isListed = try c.decode(Bool.self, forKey: .listed)
            } else {
                // Without `listed` the stamp is required: `{}` is no answer.
                isListed = try c.decode(String.self, forKey: .updatedAt) != Self.goZeroTime
            }
        }
    }
}

/// What the connectors section reads is there but can't be used; the
/// message says which and why.
package struct AssistantConnectorsReadError: LocalizedError, Equatable {
    package let message: String
    package var errorDescription: String? { message }
}

private extension DecodingError {
    /// The coding path and the decoder's own description, which
    /// `localizedDescription` drops.
    var detail: String {
        let context: Context
        switch self {
        case let .typeMismatch(_, c), let .valueNotFound(_, c), let .keyNotFound(_, c), let .dataCorrupted(c): context = c
        @unknown default: return String(describing: self)
        }
        let path = context.codingPath.map { $0.intValue.map(String.init) ?? $0.stringValue }.joined(separator: ".")
        return path.isEmpty ? context.debugDescription : "\(path): \(context.debugDescription)"
    }
}
