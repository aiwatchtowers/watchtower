import Foundation
import Testing
import Yams
@testable import WatchtowerCore

/// `GoYAMLText` (#2850): a config is read and written as Go's yaml.v3 reads
/// it, or the write refuses, naming the key.
@Suite("Go YAML text")
struct GoYAMLTextTests {
    /// `!!binary` decodes exactly as Go's `base64.StdEncoding`: line breaks
    /// are skipped, padding is whole and only at the end; Foundation alone
    /// takes `YQ===` as "a".
    @Test("A !!binary scalar decodes as Go's base64.StdEncoding decodes it", arguments: [
        ("YQ==", "a"), ("YR==", "a"), ("YWI=", "ab"), ("YWJj", "abc"), ("", ""), ("YW\nE=", "aa"), ("YQ=\n=", "a"),
        ("YQ===", nil), ("YQ=", nil), ("Y=Q=", nil), ("====", nil), ("Y===", nil), ("YQ", nil), ("YQ= =", nil),
        ("YW E=", nil), ("YWE!", nil), ("=YWE", nil)
    ] as [(String, String?)])
    func strictBase64(_ scalar: String, _ want: String?) {
        #expect(GoYAMLText.base64(scalar).flatMap { String(bytes: $0, encoding: .utf8) } == want, "\(scalar)")
    }

    /// An explicitly `!!binary` value Go refuses is never Yams's fallback
    /// string: a write's load keeps it as `Data`, which a write refuses
    /// unless the edit replaced it; a read rejects the file.
    @Test("An undecodable !!binary loads as Data for a write, never as its text")
    func undecodableBinaryLoadsAsData() throws {
        let text = "ai:\n  background_runs: !!binary a\n"
        #expect(throws: GoYAMLText.GoRejects.self) { try GoYAMLText.read(yaml: text) }
        let yaml = try #require(try GoYAMLText.load(yaml: text, forWrite: true) as? [String: Any])
        #expect((yaml["ai"] as? [String: Any])?["background_runs"] is Data)
        #expect(GoYAMLText.unwritableBinary(in: yaml)?.key == "ai.background_runs")
    }

    /// The writers' closed allowlist (#2850): a node outside it refuses a
    /// write, naming its key. Each case is what yaml.v3 reads differently
    /// from what Yams would write, or what Go refuses outright.
    @Test("A write refuses a node outside the allowlist, naming its key", arguments: [
        ("a: ! on\n", "a"),
        ("a: ! 1:30\n", "a"),
        ("a: ! null\n", "a"),
        ("ai:\n  background_runs: !!int allowed\n", "ai.background_runs"),
        ("a: !!int 12\n", "a"),
        ("a: !foo x\n", "a"),
        ("base: &c {x: 1}\nai:\n  !!str <<: *c\n", "ai.<<"),
        ("base: &c {x: 1}\nai:\n  ! <<: *c\n", "ai.<<"),
        ("base: &c {x: 1}\n! <<: *c\n", "<<"),
        ("! 1: x\n", "1"),
        ("ai: {1: x, background_runs: allowed}\n", "ai.1"),
        ("~: x\n", "~"),
        ("true: x\n", "true"),
        ("? [a, b]\n: x\n", "config.yaml"),
        ("ai:\n  ? {a: b}\n  : x\n", "ai"),
        ("base: &c {x: 1}\nai:\n  <<: [*c, x]\n", "ai.<<"),
        ("ai:\n  <<: x\n", "ai.<<"),
        ("!!binary YWk=:\n  background_runs: paused\n", "YWk="),
        ("ai:\n  !!binary YmFja2dyb3VuZF9ydW5z: paused\n", "ai.YmFja2dyb3VuZF9ydW5z")
    ])
    func writeRefusesOutsideTheAllowlist(_ text: String, _ key: String) throws {
        #expect { try GoYAMLText.load(yaml: text, forWrite: true) } throws: { error in
            (error as? GoYAMLText.Unwritable)?.key == key
        }
    }

    /// What the allowlist keeps: string keys (quoted ones included, `!!str`
    /// on text that reads as a string anyway), untagged and `!!str`
    /// values, `!!binary` text, a plain `<<` over a mapping or a list of
    /// them; collections are free.
    @Test("A write keeps what fits the allowlist", arguments: [
        "a: on\nb: 1:30\nc: ~\n",
        "\"1\": x\n'~': y\n",
        "!!str a: x\n",
        "a: !!str 12\nb: \"x\"\n",
        "a: !!binary Y29kZXg=\n",
        "base: &c {x: 1}\nai:\n  <<: *c\n",
        "b1: &c {x: 1}\nb2: &d {y: 2}\nai:\n  <<: [*c, *d]\n",
        "\"<<\": x\n",
        "a: [1, {b: c}]\n"
    ])
    func writeKeepsTheAllowlist(_ text: String) throws {
        #expect(try GoYAMLText.load(yaml: text, forWrite: true) != nil)
    }

    /// A read refuses only what yaml.v3 refuses (or a `<<` whose meaning
    /// differs): Go then reads no config at all. A key that is no string
    /// keeps the file readable; the mapping holding it is one Go decodes as
    /// `map[any]any` (`anyKeyed`). Never a crash on a complex key.
    @Test("A read rejects the files Go cannot read", arguments: [
        ("ai:\n  background_runs: !!int allowed\n", "ai.background_runs"),
        ("a: !!bool on\n", "a"),
        ("a: !!int 1.0\n", "a"),
        ("a: !!timestamp 2001-12-14\n", "a"),
        ("workbench:\n  default_agent: !!binary Y29k!ZXg=\n", "workbench.default_agent"),
        ("!!binary a!: x\n", "a!"),
        ("base: &c {background_runs: paused}\nai:\n  !!str <<: *c\n", "ai.<<"),
        ("base: &c {background_runs: paused}\nai:\n  ! <<: *c\n", "ai.<<"),
        ("base: &c {x: 1}\nai:\n  <<: [*c, x]\n", "ai.<<"),
        ("ai:\n  <<: x\n", "ai.<<"),
        ("ai: {! 1: x, background_runs: allowed}\n", "ai.1"),
        ("ai:\n  !!str 1: x\n", "ai.1"),
        ("? [a, b]\n: x\n", "config.yaml"),
        ("ai:\n  ? [a, b]\n  : x\n", "ai")
    ])
    func readRejects(_ text: String, _ key: String) throws {
        #expect { try GoYAMLText.read(yaml: text) } throws: { error in
            (error as? GoYAMLText.GoRejects)?.key == key
        }
    }

    @Test("A read takes what Go reads; a non-string key marks its mapping", arguments: [
        ("ai: {1: x, background_runs: allowed}\n", ["ai"]),
        ("ai: {~: x}\nb: {true: y}\n", ["ai", "b"]),
        ("~: x\n1: y\n", []),
        ("ai:\n  !foo a: x\n", ["ai"]),
        ("a: ! on\nb: ! 1:30\nc: !!int 12\nd: !!float 1\ne: !foo x\n", []),
        ("base: &c {1: x}\nai:\n  <<: *c\n  background_runs: allowed\n", ["base"]),
        ("\"<<\": x\n!!str a: y\n", [])
    ] as [(String, [String])])
    func readTakes(_ text: String, _ anyKeyed: [String]) throws {
        #expect(try GoYAMLText.read(yaml: text).anyKeyed == Set(anyKeyed))
    }
}
