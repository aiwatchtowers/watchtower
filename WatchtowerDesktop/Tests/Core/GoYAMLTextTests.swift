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
        ("base: &x\n  - background_runs: allowed\nai:\n  <<: *x\n", "ai.<<"),
        ("x: &x\n  - {k: 1}\nb:\n  <<: *x\n", "b.<<"),
        ("x: &x [{k: 1}]\nb:\n  <<: [*x]\n", "b.<<"),
        ("a: !!set {x, y}\n", "a"),
        ("a: !!omap [{x: 1}]\n", "a"),
        ("ai:\n  b: !!pairs [{x: 1}]\n", "ai.b"),
        ("!!binary YWk=:\n  background_runs: paused\n", "YWk="),
        ("ai:\n  !!binary YmFja2dyb3VuZF9ydW5z: paused\n", "ai.YmFja2dyb3VuZF9ydW5z")
    ])
    func writeRefusesOutsideTheAllowlist(_ text: String, _ key: String) throws {
        #expect { try GoYAMLText.load(yaml: text, forWrite: true) } throws: { error in
            (error as? GoYAMLText.Unwritable)?.key == key
        }
    }

    /// A read refuses only what yaml.v3 refuses (or a `<<` whose meaning
    /// differs): Go then reads no config at all. A key that is no string
    /// keeps the file readable; the mapping holding it is one Go decodes as
    /// `map[any]any` (`anyKeyed`). Never a crash on a complex key.
    @Test("A read rejects the files Go cannot read", arguments: [
        ("ai:\n  background_runs: !!int allowed\n", "ai.background_runs"),
        ("a: !!bool on\n", "a"),
        ("a: !!int 1.0\n", "a"),
        ("a: !!timestamp 2001-02-30\n", "a"),
        ("workbench:\n  default_agent: !!binary Y29k!ZXg=\n", "workbench.default_agent"),
        ("!!binary a!: x\n", "a!"),
        ("base: &c {background_runs: paused}\nai:\n  !!str <<: *c\n", "ai.<<"),
        ("base: &c {background_runs: paused}\nai:\n  ! <<: *c\n", "ai.<<"),
        ("base: &c {x: 1}\nai:\n  <<: [*c, x]\n", "ai.<<"),
        ("ai:\n  <<: x\n", "ai.<<"),
        // yaml.v3 merges an alias only of a mapping, never of a list.
        ("base: &x\n  - background_runs: allowed\nai:\n  <<: *x\n", "ai.<<"),
        ("x: &x\n  - {k: 1}\nb:\n  <<: *x\nai:\n  background_runs: allowed\n", "b.<<"),
        ("x: &x [{k: 1}]\nb:\n  <<: [*x]\n", "b.<<"),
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
        ("\"<<\": x\n!!str a: y\n", []),
        // Only the value Go decodes counts: a mapping's own key shadows a
        // merged one, the first operand holding a key the later ones.
        ("<<: {ai: {1: x}}\nai:\n  background_runs: allowed\n", []),
        ("<<: [{ai: {background_runs: paused}}, {ai: {1: x}}]\n", []),
        ("<<: [{ai: {1: x}}, {ai: {background_runs: paused}}]\n", ["ai"]),
        ("<<: {ai: {1: x}}\nzz: {<<: {ai: {background_runs: paused}}}\n", ["ai"]),
        // The merge operands yaml.v3 takes: a mapping written in place or
        // aliased, a list of them written in place (anchored or not).
        ("<<: [{a: 1}]\n", []),
        ("<<: &s [{a: 1}]\n", []),
        ("b1: &c {x: 1}\nb2: &d {y: 2}\nai:\n  <<: [*c, *d]\n", []),
        ("a: !!timestamp 2001-12-14\nb: !!set {x, y}\n", [])
    ] as [(String, [String])])
    func readTakes(_ text: String, _ anyKeyed: [String]) throws {
        #expect(try GoYAMLText.read(yaml: text).anyKeyed == Set(anyKeyed))
    }
    /// An explicitly tagged core scalar reads exactly as yaml.v3's `resolve`
    /// takes it (each row checked against yaml.v3 v3.0.1): an int past
    /// int64 falls back to uint64, a leading `_` is never a number, a float
    /// out of range or a uint64 under `!!float` is refused, a timestamp is
    /// one of Go's four layouts with its fields in range (#2850).
    @Test("An explicit core tag reads as yaml.v3 resolves it", arguments: [
        ("!!int 9223372036854775807", true), ("!!int 9223372036854775808", true),
        ("!!int 18446744073709551615", true), ("!!int 18446744073709551616", false),
        ("!!int -9223372036854775808", true), ("!!int -9223372036854775809", false),
        ("!!int +9223372036854775808", false), ("!!int +12", true), ("!!int _1", false), ("!!int 1_0", true),
        ("!!int +_1", true), ("!!int 0x_1F", true), ("!!int 0xFFFFFFFFFFFFFFFF", true), ("!!int 0b101", true),
        ("!!int -0b101", true), ("!!int 0o17", true), ("!!int 0O17", true), ("!!int 017", true), ("!!int 08", false),
        ("!!int 0", true), ("!!int 0x", false), ("!!int .5", false), ("!!int 1.0", false), ("!!int 2001-12-14", false),
        ("!!int <<", false), ("!!int \"12\"", true), ("!!int ._5", false),
        ("!!float _1.5", false), ("!!float 1e999", false), ("!!float -1e999", false), ("!!float 1e-999", true),
        ("!!float 1_0.5", true), ("!!float 1", true), ("!!float 9223372036854775808", false), ("!!float 0x1F", true),
        ("!!float .5", true), ("!!float .5e3", true), ("!!float .5_0", true), ("!!float .5e999", false),
        ("!!float -.5", true), ("!!float +.inf", true), ("!!float -.nan", false), ("!!float .NaN", true),
        ("!!float 1.", true), ("!!float 1e5", true), ("!!float 1E+5", true), ("!!float abc", false),
        ("!!float ._5", false), ("!!float .5e1_0", true), ("!!float .5__0", false), ("!!float .5_", false),
        ("!!null ~", true), ("!!null", true), ("!!null \"\"", true), ("!!bool yes", false), ("!!bool True", true),
        ("!!timestamp 2001-12-14", true), ("!!timestamp 2001-1-4", true), ("!!timestamp 2001-02-30", false),
        ("!!timestamp 2001-13-01", false), ("!!timestamp 2001-12-14T21:59:43.10Z", true),
        ("!!timestamp 2001-12-14t21:59:43.10-05:00", true), ("!!timestamp 2001-12-14 21:59:43.10", true),
        ("!!timestamp 2001-12-14 21:59:43", true), ("!!timestamp 2001-12-14T21:59:43", false),
        ("!!timestamp 2001-12-14T25:59:43Z", false), ("!!timestamp 2001-12-14T1:2:3Z", true),
        ("!!timestamp 2001-12-14T21:59:43,10Z", true), ("!!timestamp 2001-12-14T21:59:43.10+0500", false),
        ("!!timestamp 2001-12-14 21:59:43.10 -5", false), ("!!timestamp 12", false), ("!!timestamp foo", false),
        ("!!timestamp 02001-12-14", false), ("!!timestamp 2001-12-14x", false), ("!!timestamp 2000-02-29", true),
        ("!!timestamp 2001-02-29", false), ("!!timestamp 2001-12-14T21:59:60Z", false),
        ("!!timestamp 2001-12-14T21:59:43+24:00", true), ("!!timestamp 2001-12-14T21:59:43+05:60", true),
        ("!!timestamp 2001-12-14T21:59:43+25:00", false), ("!!timestamp 2001-12-14T21:59:43+05:61", false),
        ("!!timestamp 2001-12-14T24:00:00Z", false), ("!!timestamp 2001-12-14T21:59:43.1234567891234Z", true),
        ("!!timestamp 2001-12-14T21:59:43.Z", false), ("!!timestamp 2001-12-14T21:59:43z", false),
        ("!!timestamp 2001-12-14T21:59:43+5:00", false), ("!!timestamp 2001-12-14  21:59:43", true),
        ("!!timestamp 2001-12-0", false), ("!!timestamp 2001-0-1", false), ("!!timestamp 2001-12-14T21:059:43Z", false),
        ("!!timestamp 0000-01-01", true), ("!!timestamp 2001-12-14T21:59:43-00:00", true),
        ("!!timestamp \"2001-12-14\"", true), ("!!timestamp 2001-12-14T21:59Z", false)
    ] as [(String, Bool)])
    func explicitCoreTagReadsAsGoResolves(_ scalar: String, _ goReads: Bool) {
        let text = "a: \(scalar)\n"
        if goReads {
            #expect(throws: Never.self, "\(scalar)") { try GoYAMLText.read(yaml: text) }
        } else {
            #expect(throws: GoYAMLText.GoRejects.self, "\(scalar)") { try GoYAMLText.read(yaml: text) }
        }
    }
}
