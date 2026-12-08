import XCTest
@testable import WatchtowerCore

/// The start form's state (spec §3.1): what Run sends and when it is off.
@MainActor
final class StartFormModelTests: XCTestCase {
    private static let project = StartFormField(key: "project", label: "Project", type: .select,
                                                options: ["WT", "OPS"], required: true)
    private static let days = StartFormField(key: "days", label: "Days back", type: .number,
                                             defaultValue: .number(7), required: true, min: 1, max: 90)

    private func model(
        _ inputs: [StartFormField],
        initial: [String: StartFormValue]? = nil,
        rerunOf: Int64? = nil,
        locale: Locale = Locale(identifier: "en_US")
    ) -> StartFormModel {
        let subject = StartFormSubject(id: 5, name: "ACME report", lead: "Weekly numbers.", inputs: inputs, mode: .run)
        return StartFormModel(subject: subject, initial: initial ?? StartFormPrefill.defaults(inputs),
                              rerunOf: rerunOf, locale: locale)
    }

    /// Values and fields compare byte for byte, as Go does (and the Kit's
    /// copy): an NFC value and its NFD twin are different.
    func testNFCAndNFDDiffer() {
        let nfc = "Caf\u{E9}", nfd = "Cafe\u{301}"
        XCTAssertNotEqual(StartFormValue.string(nfc), .string(nfd))
        XCTAssertEqual(StartFormValue.string(nfc), .string(nfc))
        let field = { (s: String) in
            StartFormField(key: s, label: s, type: .select, options: [s], defaultValue: .string(s))
        }
        XCTAssertNotEqual(field(nfc), field(nfd))
        XCTAssertEqual(field(nfc), field(nfc))
        XCTAssertNotEqual(StartFormField(key: "k", label: "L", type: .select, options: [nfc]),
                          StartFormField(key: "k", label: "L", type: .select, options: [nfd]))
    }

    func testRunDisabledWhileRequiredEmpty() {
        let m = model([Self.project, StartFormField(key: "ticket", label: "Ticket", type: .text, required: true)])
        XCTAssertFalse(m.canRun)
        XCTAssertEqual(m.blockingMessage, "Project is required")
        m.setText("OPS", for: "project")
        XCTAssertFalse(m.canRun, "Ticket is still empty")
        m.setText("", for: "ticket")
        XCTAssertFalse(m.canRun, "a required text left empty counts as missing")
        m.setText("ACME-1", for: "ticket")
        XCTAssertTrue(m.canRun)
        XCTAssertNil(m.blockingMessage)
        XCTAssertEqual(m.payload(), ["project": .string("OPS"), "ticket": .string("ACME-1")])
    }

    /// One number rule on the Mac and the phone: `.` and the locale's decimal
    /// separator; never sent as a string; out of range shown before send.
    func testNumberTextParsing() {
        let m = model([Self.days])
        XCTAssertEqual(m.numberText["days"], "7", "the default is shown")
        XCTAssertTrue(m.canRun)

        m.setNumberText("7", for: "days")
        XCTAssertEqual(m.payload(), ["days": .number(7)])
        m.setNumberText("7.5", for: "days")
        XCTAssertTrue(m.canRun)
        XCTAssertEqual(m.payload(), ["days": .number(7.5)])

        m.setNumberText("7,5", for: "days")
        XCTAssertFalse(m.canRun, "en_US: a comma is not a decimal separator")
        XCTAssertEqual(m.fieldErrors["days"], "Days back must be a number")

        let ru = model([Self.days], locale: Locale(identifier: "ru_RU"))
        ru.setNumberText("7,5", for: "days")
        XCTAssertTrue(ru.canRun)
        XCTAssertEqual(ru.payload(), ["days": .number(7.5)])
        ru.setNumberText("7.5", for: "days")
        XCTAssertEqual(ru.payload(), ["days": .number(7.5)], "a dot works under every locale")

        for bad in ["", "1e400", "abc", "7 days", "nan", "inf"] {
            m.setNumberText(bad, for: "days")
            XCTAssertFalse(m.canRun, "\(bad)")
        }
        m.setNumberText("", for: "days")
        XCTAssertEqual(m.fieldErrors["days"], "Days back is required")

        m.setNumberText("120", for: "days")
        XCTAssertFalse(m.canRun)
        XCTAssertEqual(m.fieldErrors["days"], "Days back must be at most 90")
        m.setNumberText("0", for: "days")
        XCTAssertEqual(m.fieldErrors["days"], "Days back must be at least 1")
        m.setNumberText(" 30 ", for: "days")
        XCTAssertTrue(m.canRun)
        XCTAssertNil(m.fieldErrors["days"])
        XCTAssertEqual(m.payload(), ["days": .number(30)])

        // An optional number left empty is not sent: the CLI fills its default.
        let optional = model([StartFormField(key: "limit", label: "Limit", type: .number)])
        XCTAssertEqual(optional.numberText["limit"], "")
        XCTAssertTrue(optional.canRun)
        optional.setNumberText("abc", for: "limit")
        XCTAssertFalse(optional.canRun)
        optional.setNumberText("", for: "limit")
        XCTAssertTrue(optional.canRun)
        XCTAssertEqual(optional.payload(), [:])
    }

    func testTextStripsNoNewlineTextareaKeeps() {
        let m = model([StartFormField(key: "title", label: "Title", type: .text),
                       StartFormField(key: "note", label: "Note", type: .textarea)])
        m.setText("one\ntwo\r\nthree\u{2028}four", for: "title")
        m.setText("one\ntwo", for: "note")
        XCTAssertEqual(m.payload(), ["title": .string("one two three four"), "note": .string("one\ntwo")])
    }

    func testToggleAndNoticeClearsOnEdit() {
        let m = model([StartFormField(key: "dry", label: "Dry", type: .toggle, defaultValue: .bool(true))])
        XCTAssertEqual(m.payload(), ["dry": .bool(true)])
        m.notice = StartFormModel.finishFirstNotice
        m.setToggle(false, for: "dry")
        XCTAssertNil(m.notice, "the next edit clears the notice")
        XCTAssertEqual(m.payload(), ["dry": .bool(false)])
    }

    /// A rerun's prefilled values come in as given; a number shows as text;
    /// the source run is named for the panel's rerun note.
    func testInitialValuesShowInTheFields() {
        let m = model([Self.project, Self.days], initial: ["project": .string("OPS"), "days": .number(30.5)],
                      rerunOf: 41)
        XCTAssertEqual(m.values["project"], .string("OPS"))
        XCTAssertEqual(m.numberText["days"], "30.5")
        XCTAssertTrue(m.canRun)
        XCTAssertEqual(m.rerunOf, 41)
        XCTAssertTrue(m.prefilled)
        XCTAssertFalse(model([Self.days]).prefilled)
    }

    /// Clearing a select takes the key out (an optional select back to no
    /// choice; a remembered choice is clearable); a text keeps "".
    func testClearedSelectDropsTheKeyTextKeepsEmpty() {
        let m = model([StartFormField(key: "project", label: "Project", type: .select, options: ["WT", "OPS"]),
                       StartFormField(key: "title", label: "Title", type: .text, defaultValue: .string("Weekly")),
                       StartFormField(key: "note", label: "Note", type: .textarea)],
                      initial: ["project": .string("OPS"), "title": .string("Weekly")])
        m.setText("", for: "project")
        m.setText("", for: "title")
        m.setText("", for: "note")
        XCTAssertEqual(m.payload(), ["title": .string(""), "note": .string("")])
        XCTAssertTrue(m.canRun)
        let required = model([Self.project], initial: ["project": .string("OPS")])
        required.setText("", for: "project")
        XCTAssertNil(required.values["project"])
        XCTAssertEqual(required.blockingMessage, "Project is required")
    }

    /// The range messages read as the CLI's (Go's 'g' number text).
    func testRangeMessageUsesGoNumberText() {
        let m = model([StartFormField(key: "rows", label: "Rows", type: .number, min: 0.00001, max: 1_000_000)])
        m.setNumberText("2000000", for: "rows")
        XCTAssertEqual(m.fieldErrors["rows"], "Rows must be at most 1e+06")
        m.setNumberText("0", for: "rows")
        XCTAssertEqual(m.fieldErrors["rows"], "Rows must be at least 1e-05")
    }
}
