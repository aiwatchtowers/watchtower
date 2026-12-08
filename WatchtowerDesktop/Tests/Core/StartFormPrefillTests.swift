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

    /// The schema decodes as `automations.InputsJSON` writes it; an unknown
    /// type renders as text.
    func testFieldDecoding() throws {
        let json = #"[{"key":"project","label":"Project","type":"select","options":["WT","OPS"],"default":"WT","#
            + #""required":true},{"key":"days","label":"Days back","type":"number","default":7,"min":1,"max":90},"#
            + #"{"key":"when","label":"When","type":"date"}]"#
        let fields = try JSONDecoder().decode([StartFormField].self, from: Data(json.utf8))
        XCTAssertEqual(fields, [
            StartFormField(key: "project", label: "Project", type: .select, options: ["WT", "OPS"],
                           defaultValue: .string("WT"), required: true),
            StartFormField(key: "days", label: "Days back", type: .number, defaultValue: .number(7), min: 1, max: 90),
            StartFormField(key: "when", label: "When", type: .text)
        ])
    }

    /// Values travel as one JSON object, keys sorted (the `--input` text).
    func testValuesJSON() {
        XCTAssertEqual(StartFormValue.json(["project": .string("OPS"), "days": .number(7), "dry": .bool(true),
                                            "ratio": .number(7.5), "path": .string("a/b")]),
                       #"{"days":7,"dry":true,"path":"a/b","project":"OPS","ratio":7.5}"#)
        XCTAssertEqual(StartFormValue.json([:]), "{}")
    }
}
