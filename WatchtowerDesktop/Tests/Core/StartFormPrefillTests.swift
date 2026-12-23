import XCTest
@testable import WatchtowerCore

/// The start form's prefill rule (spec §2, D8/D10) against the fixture the
/// phone's Kit copy reads too (`WatchtowerKit/Tests/Fixtures/automations`).
final class StartFormPrefillTests: XCTestCase {
    private struct Case: Decodable {
        let name: String
        let schema: [StartFormField]
        let remembered: [String: StartFormValue]?
        let want: [String: StartFormValue]
    }

    private struct Fixture: Decodable { let cases: [Case] }

    private func cases() throws -> [Case] {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("WatchtowerKit/Tests/Fixtures/automations/start_form_prefill_cases.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url)).cases
    }

    func testSharedFixture() throws {
        let cases = try cases()
        XCTAssertGreaterThanOrEqual(cases.count, 10)
        for c in cases {
            XCTAssertEqual(StartFormPrefill.values(schema: c.schema, from: c.remembered), c.want, c.name)
            if c.remembered == nil {
                XCTAssertEqual(StartFormPrefill.defaults(c.schema), c.want, c.name)
            }
        }
    }

    /// A new form never looks at an earlier run (D10): the defaults only.
    func testDefaultsIgnoreNothingButTheSchema() {
        let schema = [
            StartFormField(key: "days", label: "Days back", type: .number, defaultValue: .number(7), min: 1, max: 90),
            StartFormField(key: "dry", label: "Dry", type: .toggle),
            StartFormField(key: "note", label: "Note", type: .textarea)
        ]
        XCTAssertEqual(StartFormPrefill.defaults(schema), ["days": .number(7), "dry": .bool(false)],
                       "a toggle without a default is false; a field without one stays absent")
    }

    /// The schema decodes as `automations.InputsJSON` writes it.
    func testFieldDecoding() throws {
        let json = #"[{"key":"project","label":"Project","type":"select","options":["WT","OPS"],"default":"WT","#
            + #""required":true},{"key":"days","label":"Days back","type":"number","default":7,"min":1,"max":90}]"#
        let fields = try XCTUnwrap(StartFormField.decodeList(json))
        XCTAssertEqual(fields, [
            StartFormField(key: "project", label: "Project", type: .select, options: ["WT", "OPS"],
                           defaultValue: .string("WT"), required: true),
            StartFormField(key: "days", label: "Days back", type: .number, defaultValue: .number(7), min: 1, max: 90)
        ])
        XCTAssertEqual(StartFormField.decodeList(nil), [])
        XCTAssertEqual(StartFormField.decodeList(""), [])
        XCTAssertEqual(StartFormField.decodeList("[]"), [])
    }

    /// A field of a type this build does not know (it would be shown
    /// wrongly), a value of the wrong shape for its type, or a missing key,
    /// label or type makes the whole form unreadable (nil), never a silent
    /// "no form".
    func testUnreadableForms() {
        for json in [
            #"[{"key":"when","label":"When","type":"date"}]"#,
            #"[{"key":"a","label":"A","type":"text"},{"key":"when","label":"When","type":"date","default":"x"}]"#,
            "{nope",
            #"{"key":"a"}"#,
            #"[{"key":"days","label":"Days","type":"number","default":"seven"}]"#,
            #"[{"key":"dry","label":"Dry","type":"toggle","default":"yes"}]"#,
            #"[{"key":"p","label":"P","type":"select","options":"WT"}]"#,
            #"[{"key":"days","label":"Days","type":"number","min":"1"}]"#,
            #"[{"label":"No key","type":"text"}]"#,
            #"[{"key":"nolabel","type":"text"}]"#,
            #"[{"key":"x","label":"X"}]"#
        ] {
            XCTAssertNil(StartFormField.decodeList(json), json)
        }
    }

    /// AUTO-06: the confirmation names every hashed part of a field — key,
    /// label, type, options (a quoted list), range, default, required — so
    /// no two different fields read alike.
    func testSummaryNamesEveryHashedPart() {
        XCTAssertEqual(StartFormField(key: "project", label: "Project", type: .select, options: ["WT", "OPS"],
                                      defaultValue: .string("WT"), required: true).summary,
                       #"Project (key project; select ["WT","OPS"]; default "WT"; required)"#)
        XCTAssertEqual(StartFormField(key: "days", label: "Days back", type: .number, defaultValue: .number(7),
                                      min: 1, max: 1_000_000).summary,
                       "Days back (key days; number 1 to 1e+06; default 7)")
        XCTAssertEqual(StartFormField(key: "n", label: "N", type: .number, min: 0.5).summary,
                       "N (key n; number from 0.5)")
        XCTAssertEqual(StartFormField(key: "n", label: "N", type: .number, max: 3).summary, "N (key n; number up to 3)")
        XCTAssertEqual(StartFormField(key: "note", label: "Note", type: .textarea).summary, "Note (key note; textarea)")
        let on = StartFormField(key: "dry", label: "Dry", type: .toggle, defaultValue: .bool(true))
        let off = StartFormField(key: "dry", label: "Dry", type: .toggle, defaultValue: .bool(false))
        XCTAssertEqual(on.summary, "Dry (key dry; toggle; default on)")
        XCTAssertNotEqual(on.summary, off.summary, "forms differing only in a toggle default read differently")
        XCTAssertEqual(StartFormField.summary([on, StartFormField(key: "note", label: "Note", type: .textarea)]),
                       "Dry (key dry; toggle; default on) · Note (key note; textarea)")
        // A key-only edit and a comma inside an option change the text.
        XCTAssertNotEqual(StartFormField(key: "dry", label: "Dry", type: .toggle, defaultValue: .bool(true)).summary,
                          StartFormField(key: "draft", label: "Dry", type: .toggle, defaultValue: .bool(true)).summary)
        let merged = StartFormField(key: "r", label: "Region", type: .select, options: ["North, South", "East"])
        let split = StartFormField(key: "r", label: "Region", type: .select, options: ["North", "South", "East"])
        XCTAssertEqual(merged.summary, #"Region (key r; select ["North, South","East"])"#)
        XCTAssertNotEqual(merged.summary, split.summary)
        XCTAssertEqual(StartFormField(key: "t", label: "T", type: .text, defaultValue: .string(#"say "hi""#)).summary,
                       #"T (key t; text; default "say \"hi\"")"#)
    }

    /// Go's `formatInputNumber` (strconv 'g', -1): the range messages read
    /// as the CLI's.
    func testGoNumberText() {
        let cases: [(Double, String)] = [
            (7, "7"), (7.5, "7.5"), (90, "90"), (100_000, "100000"), (1_000_000, "1e+06"), (1_500_000, "1.5e+06"),
            (0.0001, "0.0001"), (0.00001, "1e-05"), (1e21, "1e+21"), (-3, "-3"), (-0.25, "-0.25"), (0, "0"),
            (123_456.5, "123456.5"), (1e100, "1e+100"), (-0.0, "-0"), (-1_000_000, "-1e+06")
        ]
        for (n, want) in cases { XCTAssertEqual(StartFormValue.goNumberText(n), want, "\(n)") }
    }

    /// Values travel as one JSON object, keys sorted (the `--input` text).
    func testValuesJSON() {
        XCTAssertEqual(StartFormValue.json(["project": .string("OPS"), "days": .number(7), "dry": .bool(true),
                                            "ratio": .number(7.5), "path": .string("a/b")]),
                       #"{"days":7,"dry":true,"path":"a/b","project":"OPS","ratio":7.5}"#)
        XCTAssertEqual(StartFormValue.json([:]), "{}")
    }
}
