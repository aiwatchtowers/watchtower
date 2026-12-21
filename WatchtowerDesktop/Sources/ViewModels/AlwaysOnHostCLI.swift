import Foundation
import WatchtowerCore

/// The `watchtower aoh …` verbs the Always-on host section of Settings →
/// Mobile reads and drives (AOH Phase 1 Task 29, UI spec
/// `docs/superpowers/specs/2026-12-13-aoh-phase1-ui-design.md`). Every read is `--json`;
/// Desktop never opens `aoh.json`, a key file or the sidecar
/// (`DesktopNeverOpensTheSidecarTests`).
struct AlwaysOnHostCLI {
    /// `aoh status --json` (Task 26, Task 35): the link, the status block the
    /// primary's daemon last wrote (read without the hub), a removal under
    /// way and the removed hosts still kept.
    struct Status: Decodable, Equatable {
        let linked: Bool
        let role: String
        let status: Block?
        let unlinking: Unlinking?
        let removed: [Removed]

        enum CodingKeys: String, CodingKey { case linked, role, status, unlinking, removed }

        init(linked: Bool, role: String = "", status: Block?, unlinking: Unlinking? = nil, removed: [Removed] = []) {
            self.linked = linked
            self.role = role
            self.status = status
            self.unlinking = unlinking
            self.removed = removed
        }

        init(from decoder: any Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            linked = try c.decodeIfPresent(Bool.self, forKey: .linked) ?? false
            role = try c.decodeIfPresent(String.self, forKey: .role) ?? ""
            status = try c.decodeIfPresent(Block.self, forKey: .status)
            unlinking = try c.decodeIfPresent(Unlinking.self, forKey: .unlinking)
            removed = try c.decodeIfPresent([Removed].self, forKey: .removed) ?? []
        }
    }

    /// The `aoh` block of `hub status --json` (`hub.AOHStatus`). Absent keys
    /// read as empty; times stay strings until shown.
    struct Block: Decodable, Equatable {
        struct Lease: Decodable, Equatable {
            /// held | held_by_other | free | unknown
            var state = ""
            /// primary | aoh
            var holder = ""
            var handbackRequested = false

            enum CodingKeys: String, CodingKey {
                case state, holder
                case handbackRequested = "handback_requested"
            }

            init(state: String = "", holder: String = "", handbackRequested: Bool = false) {
                self.state = state
                self.holder = holder
                self.handbackRequested = handbackRequested
            }

            init(from decoder: any Decoder) throws {
                let c = try decoder.container(keyedBy: CodingKeys.self)
                state = try c.decodeIfPresent(String.self, forKey: .state) ?? ""
                holder = try c.decodeIfPresent(String.self, forKey: .holder) ?? ""
                handbackRequested = try c.decodeIfPresent(Bool.self, forKey: .handbackRequested) ?? false
            }
        }

        var role = ""
        var lease = Lease()
        var reasons: [String] = []
        var relayUnavailableSince = ""
        var version = ""
        var peerVersion = ""
        var stalledAccounts: [String] = []
        var peerName = ""
        /// pi | server | mac
        var peerKind = ""
        var linkedAt = ""
        var peerLastSeen = ""
        /// key | plan | none | ""
        var llmRoute = ""
        /// allowed | paused | ""
        var backgroundAI = ""
        var unlinking = false
        var asOf = ""

        enum CodingKeys: String, CodingKey {
            case role, lease, reasons, version, unlinking
            case relayUnavailableSince = "relay_unavailable_since"
            case peerVersion = "peer_version"
            case stalledAccounts = "stalled_accounts"
            case peerName = "peer_name"
            case peerKind = "peer_kind"
            case linkedAt = "linked_at"
            case peerLastSeen = "peer_last_seen"
            case llmRoute = "llm_route"
            case backgroundAI = "background_ai"
            case asOf = "as_of"
        }

        init() {}

        init(from decoder: any Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            func text(_ key: CodingKeys) throws -> String { try c.decodeIfPresent(String.self, forKey: key) ?? "" }
            role = try text(.role)
            lease = try c.decodeIfPresent(Lease.self, forKey: .lease) ?? Lease()
            // A nil Go slice is JSON null: an empty list, never a decode failure.
            reasons = try c.decodeIfPresent([String].self, forKey: .reasons) ?? []
            relayUnavailableSince = try text(.relayUnavailableSince)
            version = try text(.version)
            peerVersion = try text(.peerVersion)
            stalledAccounts = try c.decodeIfPresent([String].self, forKey: .stalledAccounts) ?? []
            peerName = try text(.peerName)
            peerKind = try text(.peerKind)
            linkedAt = try text(.linkedAt)
            peerLastSeen = try text(.peerLastSeen)
            llmRoute = try text(.llmRoute)
            backgroundAI = try text(.backgroundAI)
            unlinking = try c.decodeIfPresent(Bool.self, forKey: .unlinking) ?? false
            asOf = try text(.asOf)
        }
    }

    /// `unlinking` of `aoh status --json`: a removal recorded and not done.
    struct Unlinking: Decodable, Equatable {
        /// handback | removed | rotate | hub_off | grants | drop
        let step: String
        let goneForGood: Bool

        enum CodingKeys: String, CodingKey {
            case step
            case goneForGood = "gone_for_good"
        }

        init(step: String, goneForGood: Bool = false) {
            self.step = step
            self.goneForGood = goneForGood
        }

        init(from decoder: any Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            step = try c.decodeIfPresent(String.self, forKey: .step) ?? ""
            goneForGood = try c.decodeIfPresent(Bool.self, forKey: .goneForGood) ?? false
        }
    }

    /// A removed host kept until its zone is deleted (Task 35, D6).
    struct Removed: Decodable, Equatable {
        let workspaceLinkID: String
        let name: String
        let removedAt: String
        let goneForGood: Bool

        enum CodingKeys: String, CodingKey {
            case name
            case workspaceLinkID = "workspace_link_id"
            case removedAt = "removed_at"
            case goneForGood = "gone_for_good"
        }

        init(from decoder: any Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            workspaceLinkID = try c.decodeIfPresent(String.self, forKey: .workspaceLinkID) ?? ""
            name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
            removedAt = try c.decodeIfPresent(String.self, forKey: .removedAt) ?? ""
            goneForGood = try c.decodeIfPresent(Bool.self, forKey: .goneForGood) ?? false
        }
    }

    /// `aoh accounts --json` (Task 24, `oauth.AccountsView`): this Mac's
    /// accounts and Quick Connections with the host's state of each, from
    /// the host's last applied record (`as_of`, in relay time).
    struct Accounts: Decodable, Equatable {
        struct Account: Decodable, Equatable {
            let source: String
            let id: Int64
            let display: String
            /// signed_in | revoked | error | none | unknown
            let hostState: String

            enum CodingKeys: String, CodingKey {
                case source, id, display
                case hostState = "host_state"
            }
        }

        struct Connection: Decodable, Equatable {
            let id: Int64
            let name: String
            let hostState: String

            enum CodingKeys: String, CodingKey {
                case id, name
                case hostState = "host_state"
            }
        }

        /// A connection on the host that this Mac no longer has.
        struct HostConnection: Decodable, Equatable {
            let name: String
            let state: String
        }

        let found: Bool
        let accounts: [Account]
        let connections: [Connection]
        let hostOnlyConnections: [HostConnection]
        let asOf: String
        let relayNow: String

        enum CodingKeys: String, CodingKey {
            case found, accounts, connections
            case hostOnlyConnections = "host_only_connections"
            case asOf = "as_of"
            case relayNow = "relay_now"
        }

        init(from decoder: any Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            found = try c.decodeIfPresent(Bool.self, forKey: .found) ?? false
            accounts = try c.decodeIfPresent([Account].self, forKey: .accounts) ?? []
            connections = try c.decodeIfPresent([Connection].self, forKey: .connections) ?? []
            hostOnlyConnections = try c.decodeIfPresent([HostConnection].self, forKey: .hostOnlyConnections) ?? []
            asOf = try c.decodeIfPresent(String.self, forKey: .asOf) ?? ""
            relayNow = try c.decodeIfPresent(String.self, forKey: .relayNow) ?? ""
        }
    }

    nonisolated static let statusArgs = ["aoh", "status", "--json"]
    nonisolated static let accountsArgs = ["aoh", "accounts", "--json"]
    nonisolated static let unlinkArgs = ["aoh", "unlink", "--json", "--stream"]

    nonisolated static func acceptArgs(code: String) -> [String] {
        ["aoh", "accept", "--code", code, "--json", "--stream"]
    }

    nonisolated static func goneForGoodArgs(link: String) -> [String] {
        ["aoh", "unlink", "--gone-for-good", "--link", link, "--json", "--stream"]
    }

    nonisolated static func signInArgs(provider: String, account: Int64) -> [String] {
        ["aoh", "signin", "--provider", provider, "--account", String(account), "--json", "--stream"]
    }

    nonisolated static func signInArgs(connection: Int64) -> [String] {
        ["aoh", "signin", "--connection", String(connection), "--json", "--stream"]
    }

    let runner: (any CLIRunnerProtocol)?

    func status() async throws -> Status { try await read(Self.statusArgs) }
    func accounts() async throws -> Accounts { try await read(Self.accountsArgs) }

    private func read<T: Decodable>(_ args: [String]) async throws -> T {
        guard let runner else { throw CLIRunnerError.binaryNotFound }
        let data = try await runner.run(args: args, timeout: MobileHubCLI.readTimeout)
        return try JSONDecoder().decode(T.self, from: data)
    }
}

/// One `watchtower aoh … --json --stream` child (accept, signin, unlink).
/// Production: `AOHCLIStreamer`; tests feed their own lines.
@MainActor
protocol AOHStreaming {
    func start(_ args: [String]) async throws -> HubPairSession
}

/// `aoh … --json --stream` through the app's `watchtower` binary, over
/// `CodeCLIProcess` (its own process group, reaped).
struct AOHCLIStreamer: AOHStreaming {
    let binaryPath: String

    func start(_ args: [String]) async throws -> HubPairSession {
        try await HubPairCLIStreamer.launch(binaryPath: binaryPath, args: args)
    }
}

/// One JSON line of an `aoh` stream; every key optional.
struct AOHStreamLine: Decodable {
    let event: String
    let url: String?
    let sas: String?
    let ok: Bool? // swiftlint:disable:this discouraged_optional_boolean
    let error: String?
    let reason: String?
    let step: String?
    let until: String?
    let goneForGood: Bool? // swiftlint:disable:this discouraged_optional_boolean
    let removed: RemovedHost?

    struct RemovedHost: Decodable {
        let name: String?
    }

    enum CodingKeys: String, CodingKey {
        case event, url, sas, ok, error, reason, step, until, removed
        case goneForGood = "gone_for_good"
    }

    nonisolated static func parse(_ text: String) -> Self? {
        guard let data = text.data(using: .utf8) else { return nil }
        return try? JSONDecoder().decode(Self.self, from: data)
    }
}
