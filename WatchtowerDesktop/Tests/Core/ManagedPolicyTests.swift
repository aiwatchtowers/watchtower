import Foundation
import Testing
@testable import WatchtowerCore
import WatchtowerTestSupport

/// POLICY-02: the Swift twin normalizes and matches exactly as Go's
/// `internal/policy`, over the one shared fixture.
@Suite("ManagedPolicy")
struct ManagedPolicyTests {
    private static func fixture() throws -> [String: Any] {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("internal/policy/testdata/policy_cases.json")
        let obj = try JSONSerialization.jsonObject(with: Data(contentsOf: url))
        return try #require(obj as? [String: Any])
    }

    /// The policy in Go's `policy show --json` shape.
    private static func goShape(_ p: ManagedPolicy) -> [String: Any] {
        func opt(_ v: Any?) -> Any { v ?? NSNull() }
        let keys: [String: Any] = [
            "AllowedSources": opt(p.allowedSources),
            "MobileSync": opt(p.mobileSync),
            "AllowedQuickConnections": opt(p.allowedQuickConnections),
            "AllowAutomationShell": opt(p.allowAutomationShell),
            "AllowedAIProviders": opt(p.allowedAIProviders),
            "AllowClaudeAITools": opt(p.allowAssistantConnectors),
            "PurgeRevokedData": opt(p.purgeRevokedData),
            "PurgeGraceHours": opt(p.purgeGraceHours),
            "AllowBackgroundAI": opt(p.allowBackgroundAI),
            "SlackApps": opt(p.slackApps.map { $0.map { ["team_id": $0.teamID, "client_id": $0.clientID] } }),
            "CompanyBundle": opt(p.companyBundle),
            "AllowAtlassianAPIToken": opt(p.allowAtlassianAPIToken),
            "AllowOwnGoogleProject": opt(p.allowOwnGoogleProject),
            "AllowCloudWhenLocalUnavailable": opt(p.allowCloudWhenLocalUnavailable)
        ]
        return [
            "managed": p.managed, "domain": Constants.bundleID, "keys": keys,
            "reserved_not_enforced": p.reservedNotEnforced,
            "errors": p.problems.map { ["key": $0.key, "problem": $0.problem] }
        ]
    }

    private static func canonical(_ v: Any) throws -> String {
        let data = try JSONSerialization.data(withJSONObject: v, options: [.sortedKeys])
        return try #require(String(bytes: data, encoding: .utf8))
    }

    @Test("every fixture case normalizes to Go's result")
    func sharedFixture() throws {
        let f = try Self.fixture()
        let cases = try #require(f["cases"] as? [[String: Any]])
        #expect(cases.count >= 20)
        for c in cases {
            let name = c["name"] as? String ?? "?"
            let raw = c["raw"] as? [String: Any] ?? [:]
            let got = try Self.canonical(Self.goShape(ManagedPolicy.normalize(raw)))
            let want = try Self.canonical(try #require(c["want"]))
            #expect(got == want, "\(name)")
        }
    }

    @Test("every fixture connection case matches as in Go, path safety included")
    func sharedConnectionCases() throws {
        let f = try Self.fixture()
        let cases = try #require(f["connection_cases"] as? [[String: Any]])
        #expect(cases.count >= 30)
        for c in cases {
            var raw: [String: Any] = [:]
            if let allowed = c["allowed"], !(allowed is NSNull) {
                raw[ManagedPolicy.Key.allowedQuickConnections.rawValue] = allowed
            }
            let got = ManagedPolicy.normalize(raw).connectionAllowed(
                kind: c["kind"] as? String ?? "", url: c["url"] as? String ?? "", command: c["command"] as? String ?? ""
            )
            #expect(got == (c["want"] as? Bool), "\(c["name"] ?? "?")")
        }
    }

    @Test("a boolean given as the integer 1 is a wrong type, read as false")
    func boolAsIntegerIsWrongType() {
        let p = ManagedPolicy.normalize(["AllowAutomationShell": NSNumber(value: 1), "AllowClaudeAITools": 1])
        #expect(p.allowAutomationShell == false)
        #expect(p.allowAssistantConnectors == false)
        #expect(!p.shellAllowed)
        #expect(p.problems.map(\.problem) == ["wrong_type", "wrong_type"])
        #expect(ManagedPolicy.normalize(["AllowAutomationShell": true]).shellAllowed)
    }

    @Test("the company keys fail closed on a wrong type; a refused bundle is no company")
    func companyKeysFailClosed() {
        let p = ManagedPolicy.normalize([
            "CompanyBundle": NSNumber(value: 1), "AllowAtlassianAPIToken": NSNumber(value: 1), "AllowOwnGoogleProject": "true"
        ])
        #expect(p.companyBundle == nil)
        #expect(!p.atlassianAPITokenAllowed)
        #expect(!p.ownGoogleProjectAllowed)
        #expect(p.problems.map(\.problem) == ["wrong_type", "wrong_type", "wrong_type"])
        #expect(p.isLocked(.allowAtlassianAPIToken))
        // {"v":1,"company":"Acme","personal":true}: MDM never carries `personal`.
        let personal = ManagedPolicy.normalize(["CompanyBundle": "eyJ2IjoxLCJjb21wYW55IjoiQWNtZSIsInBlcnNvbmFsIjp0cnVlfQ"])
        #expect(personal.companyBundle == nil)
        #expect(personal.problems == [ManagedPolicy.Problem(key: "CompanyBundle", problem: "invalid_entry")])
        #expect(!personal.isLocked(.companyBundle))
    }

    @Test("sending while the local model is missing: allowed when absent, closed by false and by a wrong type")
    func cloudWhenLocalUnavailable() {
        let key = "AllowCloudWhenLocalUnavailable"
        #expect(ManagedPolicy.none.allowCloudWhenLocalUnavailable == nil)
        #expect(ManagedPolicy.normalize([key: true]).allowCloudWhenLocalUnavailable == true)
        for closed: Any in [false, NSNumber(value: 1), "true", NSNull()] {
            let p = ManagedPolicy.normalize([key: closed])
            #expect(p.allowCloudWhenLocalUnavailable == false, "\(closed)")
            #expect(p.isLocked(.allowCloudWhenLocalUnavailable))
        }
    }

    @Test("the keys are Go's keys")
    func keysAreSameAsGo() throws {
        let f = try Self.fixture()
        let cases = try #require(f["cases"] as? [[String: Any]])
        var names = Set<String>()
        for c in cases {
            if let keys = (c["want"] as? [String: Any])?["keys"] as? [String: Any] { names.formUnion(keys.keys) }
            if let reserved = (c["want"] as? [String: Any])?["reserved_not_enforced"] as? [String] { names.formUnion(reserved) }
        }
        #expect(Set(ManagedPolicy.Key.allCases.map(\.rawValue)) == names)
    }

    @Test("no profile restricts and locks nothing")
    func noneRestrictsNothing() {
        let p = ManagedPolicy.none
        #expect(!p.managed)
        #expect(p.sourceAllowed("linear"))
        #expect(p.mobileSyncMode == "allowed")
        #expect(p.providerAllowed("codex"))
        #expect(p.assistantConnectorsAllowed)
        #expect(p.atlassianAPITokenAllowed)
        #expect(p.ownGoogleProjectAllowed)
        #expect(p.companyBundle == nil)
        #expect(ManagedPolicy.Key.allCases.allSatisfy { !p.isLocked($0) })
    }

    /// POLICY-03, fail closed: an id the policy does not know (a session
    /// agent a newer registry added) is never read as Claude; a restricting
    /// policy refuses it, no policy allows it, "" is still Claude.
    @Test("an unknown provider id is refused by a restricting policy")
    func unknownProviderFailsClosed() {
        let claudeOnly = ManagedPolicy.normalize(["AllowedAIProviders": ["claude"]])
        #expect(!claudeOnly.providerAllowed("sample-agent"))
        #expect(!claudeOnly.providerAllowed("Claude"), "byte-exact, never case-folded")
        #expect(claudeOnly.providerAllowed("claude"))
        #expect(claudeOnly.providerAllowed(""), "empty reads Claude, as Go's providers.Allowed")
        #expect(!ManagedPolicy.normalize(["AllowedAIProviders": ["codex"]]).providerAllowed(""))
        #expect(ManagedPolicy.none.providerAllowed("sample-agent"), "no profile restricts nothing")
    }

    /// POLICY-02/03 over the registry: the allowlist's ids are checked
    /// against the registry's LLM and session rows, so a third agent a
    /// policy names is allowed, a policy without it refuses it, and an id no
    /// row has still fails closed. A local registry, never `.shared`.
    @Test("the allowlist reads the registry's ids")
    func allowlistReadsTheRegistry() {
        let registry = AgentRegistry(.bundled(adding: "sample-agent", displayName: "Sample"))
        let both = ManagedPolicy.normalize(["AllowedAIProviders": ["claude", "sample-agent"]], registry: registry)
        #expect(both.allowedAIProviders == ["claude", "sample-agent"])
        #expect(both.providerAllowed("sample-agent", registry: registry))
        #expect(both.providerAllowed("claude", registry: registry))
        let claudeOnly = ManagedPolicy.normalize(["AllowedAIProviders": ["claude"]], registry: registry)
        #expect(!claudeOnly.providerAllowed("sample-agent", registry: registry))
        let unknown = ManagedPolicy.normalize(["AllowedAIProviders": ["claude", "gemini"]], registry: registry)
        #expect(unknown.allowedAIProviders == ["claude"], "an id no row has is dropped from the list")
        #expect(!unknown.providerAllowed("gemini", registry: registry))
        #expect(!both.providerAllowed("gemini", registry: registry), "no row, refused")
        #expect(!ManagedPolicy.normalize(["AllowedAIProviders": ["sample-agent"]]).providerAllowed("sample-agent"),
                "the bundled registry has no such row")
    }

    /// Go's `caps.Known` is the LLM modules (and the legacy table, whose ids
    /// are all LLM rows): a session-only agent a policy names is dropped from
    /// the list and refused, an LLM row is kept (POLICY-02/03, #2850).
    @Test("the allowlist keeps LLM rows and drops a session-only agent")
    func allowlistDropsASessionOnlyAgent() throws {
        var registry = AgentRegistry.Snapshot.bundled(adding: "sample-llm", displayName: "Sample LLM")
        var sessionOnly = try #require(registry.row("sample-llm"))
        sessionOnly.id = "sample-session"
        sessionOnly.roles.llm = false
        sessionOnly.roles.session = true
        registry.rows.append(sessionOnly)
        let reg = AgentRegistry(registry)
        #expect(!ManagedPolicy.knownProviders(in: reg).contains("sample-session"))
        #expect(ManagedPolicy.knownProviders(in: reg).contains("sample-llm"))
        let p = ManagedPolicy.normalize(["AllowedAIProviders": ["claude", "sample-llm", "sample-session"]], registry: reg)
        #expect(p.allowedAIProviders == ["claude", "sample-llm"])
        #expect(p.problems == [.init(key: "AllowedAIProviders", problem: "unknown_value")])
        #expect(p.providerAllowed("sample-llm", registry: reg))
        #expect(!p.providerAllowed("sample-session", registry: reg))
    }

    @Test("closed sets compare bytes, never canonical equivalence")
    func closedSetsCompareBytes() {
        // U+212A KELVIN SIGN is canonically equivalent to "K"; "slac\u{212A}" must not read as a known source.
        #expect(!ManagedPolicy.byteIn("\u{212A}", ["K"]))
        let p = ManagedPolicy.normalize(["AllowedSources": ["slack"]])
        #expect(!p.sourceAllowed("sla\u{0063}k".precomposedStringWithCanonicalMapping + "\u{0301}"))
    }
}
