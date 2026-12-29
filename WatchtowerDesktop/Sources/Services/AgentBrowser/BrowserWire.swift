import Foundation

/// The socket protocol between the `watchtower browser` CLI and the app's agent
/// browser: JSON lines over `<workspace db dir>/browser.sock`, a hello first,
/// then one request and one response per command. The Swift twin of Go's
/// `internal/browserwire`; both sides are pinned by the lines in
/// `internal/browserwire/testdata/*.jsonl`.
enum BrowserWire {
    static let version = 2
    /// The longest line in either direction, its newline not counted. A longer
    /// result goes into the grant's folder and the line carries its path.
    static let maxLine = 1 << 20
    /// How long a connected client has to send its hello.
    static let helloTimeout: TimeInterval = 5
    /// How long an `eval` waits for the owner's answer to its question; no answer
    /// is no. Go's `browserwire.EvalWait`; `testdata/waits.json` pins both.
    static let evalWait: Duration = .seconds(90)

    enum Command {
        static let ensure = "ensure"
        static let installGrant = "install_grant"
        static let open = "open"
        static let read = "read"
        static let act = "act"
        static let eval = "eval"
        static let screenshot = "screenshot"
        static let loginOpen = "login_open"
        static let loginState = "login_state"
        static let cookies = "cookies"
        static let status = "status"
    }

    enum Code: String, Codable, Sendable {
        case noDesktop = "no_desktop"
        case badHello = "bad_hello"
        case unknownKey = "unknown_key"
        case off
        case noGrant = "no_grant"
        case outsideGrant = "outside_grant"
        case ownerWheel = "owner_wheel"
        case timeout
        case crashed
        case closed
        case badArgs = "bad_args"
        case failed
    }

    /// A refused or failed hello or call.
    struct Failure: Error, Codable, Equatable, Sendable {
        let code: Code
        let message: String
        /// True when the command surely did nothing, which a timeout alone does not
        /// tell: the log then has it as refused, not as unfinished. Never false.
        let notRun: Bool? // swiftlint:disable:this discouraged_optional_boolean

        enum CodingKeys: String, CodingKey {
            case code, message
            case notRun = "not_run"
        }

        init(_ code: Code, _ message: String, notRun: Bool? = nil) { // swiftlint:disable:this discouraged_optional_boolean
            self.code = code
            self.message = message
            self.notRun = notRun
        }
    }

    struct Hello: Codable, Equatable, Sendable {
        let cwd: String
        let key: String
        let pid: Int
        /// The token of a connect run; no session or chat says one.
        var token: String?
        let v: Int
    }

    struct HelloReply: Codable, Equatable, Sendable {
        var error: Failure?
        let ok: Bool
    }

    struct Request: Codable, Equatable, Sendable {
        /// Always written, `null` when the command takes none.
        let args: JSON
        let cmd: String
        let id: Int64

        init(args: JSON = .null, cmd: String, id: Int64) {
            self.args = args
            self.cmd = cmd
            self.id = id
        }

        init(from decoder: Decoder) throws {
            let box = try decoder.container(keyedBy: CodingKeys.self)
            args = try box.decodeIfPresent(JSON.self, forKey: .args) ?? .null
            cmd = try box.decode(String.self, forKey: .cmd)
            id = try box.decode(Int64.self, forKey: .id)
        }
    }

    /// Exactly one of `error` and `result`: the client refuses a success
    /// without a result, so "nothing to say" is `{}`.
    struct Response: Codable, Equatable, Sendable {
        let error: Failure?
        let id: Int64
        let result: JSON?

        static func success(_ id: Int64, _ result: JSON = .object([:])) -> Self {
            Self(error: nil, id: id, result: result)
        }

        static func failure(_ id: Int64, _ error: Failure) -> Self {
            Self(error: error, id: id, result: nil)
        }
    }

    /// One wire line, its newline included: sorted keys, slashes as they are —
    /// byte for byte what Go's encoder writes for the same value.
    static func line(_ value: some Encodable) throws -> Data {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        var data = try encoder.encode(value)
        data.append(UInt8(ascii: "\n"))
        return data
    }

    static func decode<T: Decodable>(_ type: T.Type, from line: Data) throws -> T {
        try JSONDecoder().decode(type, from: line)
    }

    /// Any JSON value: the arguments and results of commands.
    enum JSON: Codable, Equatable, Sendable {
        case null
        case bool(Bool)
        case int(Int64)
        case double(Double)
        case string(String)
        case array([Self])
        case object([String: Self])

        init(from decoder: Decoder) throws {
            let box = try decoder.singleValueContainer()
            if box.decodeNil() {
                self = .null
            } else if let value = try? box.decode(Bool.self) {
                self = .bool(value)
            } else if let value = try? box.decode(Int64.self) {
                self = .int(value)
            } else if let value = try? box.decode(Double.self) {
                self = .double(value)
            } else if let value = try? box.decode(String.self) {
                self = .string(value)
            } else if let value = try? box.decode([Self].self) {
                self = .array(value)
            } else {
                self = .object(try box.decode([String: Self].self))
            }
        }

        func encode(to encoder: Encoder) throws {
            var box = encoder.singleValueContainer()
            switch self {
            case .null: try box.encodeNil()
            case let .bool(value): try box.encode(value)
            case let .int(value): try box.encode(value)
            case let .double(value): try box.encode(value)
            case let .string(value): try box.encode(value)
            case let .array(value): try box.encode(value)
            case let .object(value): try box.encode(value)
            }
        }

        /// The value as `type`; `null` reads as an empty object, so a command
        /// with only optional arguments may be sent without any.
        func decoded<T: Decodable>(as type: T.Type) throws -> T {
            let value: Self = self == .null ? .object([:]) : self
            return try JSONDecoder().decode(type, from: JSONEncoder().encode(value))
        }
    }
}

/// Whose browser it is: one instance per workbench session, per chat or per run of the
/// connect assistant.
enum BrowserKey: Hashable, Sendable {
    case session(Int64)
    case chat(Int64)
    case connect(Int64)

    /// `session:<id>`, `chat:<id>` or `connect:<run>` with a positive id in its plain form.
    init?(wire: String) {
        let parts = wire.split(separator: ":", maxSplits: 1, omittingEmptySubsequences: false)
        guard parts.count == 2, let id = Int64(parts[1]), id > 0, String(id) == parts[1] else { return nil }
        switch parts[0] {
        case "session": self = .session(id)
        case "chat": self = .chat(id)
        // The app's run numbers are below 2^53.
        case "connect" where id < 1 << 53: self = .connect(id)
        default: return nil
        }
    }

    var wire: String {
        switch self {
        case let .session(id): "session:\(id)"
        case let .chat(id): "chat:\(id)"
        case let .connect(run): "connect:\(run)"
        }
    }

    /// The connect run it is of; nil for a session or a chat.
    var connectRun: Int64? {
        switch self {
        case .session, .chat: nil
        case let .connect(run): run
        }
    }
}
