/// The start form's prefill rule (spec §2, D8/D10): the Kit's copy passes the
/// same fixture as the Mac's `StartFormPrefillTests` (WatchtowerCore).
import WatchtowerKit
import WatchtowerSync
import XCTest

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
            .deletingLastPathComponent() // WatchtowerKitTests
            .deletingLastPathComponent() // Tests
            .appendingPathComponent("Fixtures/automations/start_form_prefill_cases.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url)).cases
    }

    func testSharedFixture() throws {
        let cases = try cases()
        XCTAssertEqual(cases.count, 17)
        for c in cases {
            XCTAssertEqual(StartFormPrefill.values(schema: c.schema, from: c.remembered), c.want, c.name)
            if c.remembered == nil {
                XCTAssertEqual(StartFormPrefill.defaults(c.schema), c.want, c.name)
            }
        }
    }

    /// Keys may arrive in any order (the hub's encoder sorts them).
    /// A form edit that swaps an option, a label or a default for its NFD twin is a change: Go compares bytes, and
    /// a replica compares these values to decide whether to publish (#2683 review round 3).
    func testFormsCompareByBytes() {
        let nfc = "Caf\u{E9}", nfd = "Cafe\u{301}"
        XCTAssertEqual(nfc, nfd, "Swift's String == joins them")
        let field = { (label: String, option: String, value: String) in
            StartFormField(key: "place", label: label, type: .select, options: [option], defaultValue: .string(value))
        }
        XCTAssertEqual(field(nfc, nfc, nfc), field(nfc, nfc, nfc))
        XCTAssertNotEqual(field(nfc, nfc, nfc), field(nfd, nfc, nfc), "label")
        XCTAssertNotEqual(field(nfc, nfc, nfc), field(nfc, nfd, nfc), "option")
        XCTAssertNotEqual(field(nfc, nfc, nfc), field(nfc, nfc, nfd), "default")
        XCTAssertNotEqual(StartFormValue.string(nfc), .string(nfd))
        XCTAssertEqual(Set([field(nfc, nfc, nfc), field(nfc, nfd, nfc)]).count, 2)
        let automation = { (option: String) in
            WorkbenchAutomation(id: 1, name: "R", kind: .init(rawValue: "manual"), asksFirst: false, state: .runnable,
                                inputs: [field(nfc, option, nfc)])
        }
        XCTAssertNotEqual(automation(nfc), automation(nfd), "the automation, and so the snapshot, sees the edit")
    }

    func testFieldDecodingInAnyKeyOrder() throws {
        let json = #"[{"default":"WT","key":"project","label":"Project","options":["WT","OPS"],"required":true,"#
            + #""type":"select"},{"default":7,"key":"days","label":"Days back","max":90,"min":1,"type":"number"}]"#
        let fields = try XCTUnwrap(StartFormField.decodeList(Data(json.utf8)))
        XCTAssertEqual(fields, [
            StartFormField(key: "project", label: "Project", type: .select, options: ["WT", "OPS"],
                           defaultValue: .string("WT"), required: true),
            StartFormField(key: "days", label: "Days back", type: .number, defaultValue: .number(7), min: 1, max: 90)
        ])
        XCTAssertEqual(StartFormField.decodeList(nil), [])
        XCTAssertEqual(StartFormField.decodeList(Data("[]".utf8)), [])
    }

    /// An unknown field type, a default of the wrong shape or a missing key
    /// makes the whole form unreadable (nil), never a silent "no form".
    func testUnreadableForms() {
        for json in [
            #"[{"key":"when","label":"When","type":"date"}]"#,
            #"[{"key":"a","label":"A","type":"text"},{"key":"when","label":"When","type":"date"}]"#,
            "{nope",
            #"[{"key":"days","label":"Days","type":"number","default":"seven"}]"#,
            #"[{"key":"dry","label":"Dry","type":"toggle","default":"yes"}]"#,
            #"[{"label":"No key","type":"text"}]"#
        ] {
            XCTAssertNil(StartFormField.decodeList(Data(json.utf8)), json)
        }
    }

    /// Go's `formatInputNumber`: the same cases as the Mac's `testGoNumberText`.
    func testGoNumberText() {
        let cases: [(Double, String)] = [
            (7, "7"), (7.5, "7.5"), (90, "90"), (100_000, "100000"), (1_000_000, "1e+06"), (1_500_000, "1.5e+06"),
            (0.0001, "0.0001"), (0.00001, "1e-05"), (1e21, "1e+21"), (-3, "-3"), (-0.25, "-0.25"), (0, "0"),
            (123_456.5, "123456.5"), (1e100, "1e+100"), (-0.0, "-0"), (-1_000_000, "-1e+06")
        ]
        for (n, want) in cases { XCTAssertEqual(StartFormValue.goNumberText(n), want, "\(n)") }
    }

    /// On the wire a whole number is an integer, a fraction a double.
    func testWireValues() {
        XCTAssertEqual(StartFormValue.jsonObject(["p": .string("OPS"), "d": .number(7), "r": .number(7.5),
                                                  "t": .bool(true)]),
                       ["p": .string("OPS"), "d": .integer(7), "r": .double(7.5), "t": .bool(true)])
    }
}
