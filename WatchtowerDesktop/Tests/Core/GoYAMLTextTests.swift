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
    /// string: it loads as `Data`, which no reader takes for a value and a
    /// write refuses.
    @Test("An undecodable !!binary loads as Data, never as its text")
    func undecodableBinaryLoadsAsData() throws {
        let yaml = try #require(try GoYAMLText.load(yaml: "ai:\n  background_runs: !!binary a\n") as? [String: Any])
        #expect((yaml["ai"] as? [String: Any])?["background_runs"] is Data)
        #expect(GoYAMLText.unwritableBinary(in: yaml)?.key == "ai.background_runs")
    }

    /// yaml.v3 reads a plain scalar under the non-specific `!` tag as an
    /// untagged one (`! null` is null, `! 12` the number); Yams would make it
    /// a string. A quoted one is a string to both.
    @Test("A plain ! scalar loads as Go reads it; a quoted one stays a string")
    func nonSpecificScalar() throws {
        let yaml = try #require(try GoYAMLText.load(yaml: "a: ! null\nb: ! 12\nc: ! \"null\"\n") as? [String: Any])
        #expect(yaml["a"] is NSNull)
        #expect(yaml["b"] as? Int == 12)
        #expect(yaml["c"] as? String == "null")
    }

    /// yaml.v3 merges a plain `! <<` key; the reader does too.
    @Test("A plain ! << key merges on read")
    func nonSpecificMergeKeyReads() throws {
        let text = "base: &c {background_runs: paused}\nai:\n  ! <<: *c\n"
        let yaml = try #require(try GoYAMLText.load(yaml: text) as? [String: Any])
        #expect((yaml["ai"] as? [String: Any])?["background_runs"] as? String == "paused")
    }

    /// A write cannot keep a `! <<` merge key (Yams writes it as a string
    /// key) or a `!!binary` mapping key (Yams writes its base64 text): it
    /// refuses, naming the key.
    @Test("A write refuses a ! << merge key and a !!binary key, naming it", arguments: [
        ("base: &c {background_runs: paused}\nai:\n  ! <<: *c\n", "ai.<<"),
        ("base: &c {x: 1}\n! <<: *c\n", "<<"),
        ("!!binary YWk=:\n  background_runs: paused\n", "YWk="),
        ("ai:\n  !!binary YmFja2dyb3VuZF9ydW5z: paused\n", "ai.YmFja2dyb3VuZF9ydW5z")
    ])
    func writeRefusesUnkeepableKeys(_ text: String, _ key: String) throws {
        #expect { try GoYAMLText.load(yaml: text, forWrite: true) } throws: { error in
            (error as? GoYAMLText.Unwritable)?.key == key
        }
        #expect(try GoYAMLText.load(yaml: text) != nil, "a read still reads it")
    }
}
