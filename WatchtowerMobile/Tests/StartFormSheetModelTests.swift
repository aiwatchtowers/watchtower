import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The start form sheet's state (#2683, spec §4): what Run sends and when it is off — the same rules as the Mac's
/// `StartFormModelTests`.
@MainActor
final class StartFormSheetModelTests: XCTestCase {
    private static let project = StartFormField(key: "project", label: "Project", type: .select,
                                                options: ["WT", "OPS"], required: true)
    private static let days = StartFormField(key: "days", label: "Days back", type: .number,
                                             defaultValue: .number(7), required: true, min: 1, max: 90)

    private func model(_ fields: [StartFormField], locale: Locale = Locale(identifier: "en_US")) -> StartFormSheetModel {
        StartFormSheetModel(name: "ACME report", fields: fields, locale: locale)
    }

    func testRunDisabledWhileRequiredEmpty() {
        let m = model([Self.project, StartFormField(key: "ticket", label: "Ticket", type: .text, required: true)])
        XCTAssertFalse(m.canRun)
        XCTAssertEqual(m.blockingMessage, "Project is required")
        m.select(1, for: "project")
        XCTAssertFalse(m.canRun, "Ticket is still empty")
        m.setText("", for: "ticket")
        XCTAssertFalse(m.canRun, "a required text left empty counts as missing")
        m.setText("ACME-1", for: "ticket")
        XCTAssertTrue(m.canRun)
        XCTAssertNil(m.blockingMessage)
        XCTAssertEqual(m.input, ["project": .string("OPS"), "ticket": .string("ACME-1")])
        m.select(nil, for: "project")
        XCTAssertFalse(m.canRun, "a select cleared has no choice")
    }

    /// Two options that read alike (NFC "é" and NFD "e" + combining acute) are told apart by their bytes, as Go's
    /// validator compares them: the picker works by index, never by string equality.
    func testSelectTellsNFCAndNFDTwinsApart() {
        let nfc = "Caf\u{E9}"
        let nfd = "Cafe\u{301}"
        XCTAssertEqual(nfc, nfd, "Swift's String equality joins them")
        let m = model([StartFormField(key: "place", label: "Place", type: .select, options: [nfc, nfd], required: true)])
        m.select(1, for: "place")
        XCTAssertEqual(m.selectedIndex("place"), 1)
        guard case let .string(sent)? = m.input["place"] else { return XCTFail("a string is sent") }
        XCTAssertTrue(sent.utf8.elementsEqual(nfd.utf8), "the NFD option's own bytes")
        m.select(0, for: "place")
        XCTAssertEqual(m.selectedIndex("place"), 0)
        m.select(5, for: "place")
        XCTAssertNil(m.selectedIndex("place"), "an index out of range clears the choice")
    }

    /// The decimal pad has no minus: a field that may go below zero gets the keyboard with punctuation.
    func testNumberKeyboard() {
        let field = { (min: Double?) in StartFormField(key: "n", label: "N", type: .number, min: min) }
        XCTAssertEqual(StartFormSheetModel.keyboard(for: field(0)), .decimalPad)
        XCTAssertEqual(StartFormSheetModel.keyboard(for: field(1)), .decimalPad)
        XCTAssertEqual(StartFormSheetModel.keyboard(for: field(-5)), .numbersAndPunctuation)
        XCTAssertEqual(StartFormSheetModel.keyboard(for: field(nil)), .numbersAndPunctuation)
        let m = model([field(nil)])
        m.setNumberText("-3", for: "n")
        XCTAssertEqual(m.input, ["n": .integer(-3)])
    }

    /// Only ASCII digits make a number: another script's digits get the plain "must be a number", never a value.
    func testOtherScriptsDigitsAreNotANumber() {
        let m = model([Self.days])
        m.setNumberText("\u{0667}", for: "days") // Arabic-Indic seven
        XCTAssertFalse(m.canRun)
        XCTAssertEqual(m.fieldErrors["days"], "Days back must be a number")
        XCTAssertNil(m.input["days"])
        m.setNumberText("\u{0967}", for: "days") // Devanagari seven
        XCTAssertEqual(m.fieldErrors["days"], "Days back must be a number")
    }

    /// The stepper holds the value inside min/max; typed text follows the Mac's rule — `.` and the locale's decimal
    /// separator, never sent as a string, out of range shown before send.
    func testNumberBounds() {
        let m = model([Self.days])
        XCTAssertEqual(m.numberText["days"], "7", "the default is shown")
        m.step("days", by: 1)
        XCTAssertEqual(m.input, ["days": .integer(8)])
        XCTAssertEqual(m.numberText["days"], "8")
        m.setNumberText("90", for: "days")
        m.step("days", by: 1)
        XCTAssertEqual(m.number("days"), 90, "the stepper stops at max")
        m.setNumberText("1", for: "days")
        m.step("days", by: -1)
        XCTAssertEqual(m.number("days"), 1, "the stepper stops at min")

        m.setNumberText("7.5", for: "days")
        XCTAssertTrue(m.canRun)
        XCTAssertEqual(m.input, ["days": .double(7.5)])
        m.setNumberText("7,5", for: "days")
        XCTAssertFalse(m.canRun, "en_US: a comma is not a decimal separator")
        XCTAssertEqual(m.fieldErrors["days"], "Days back must be a number")

        let ru = model([Self.days], locale: Locale(identifier: "ru_RU"))
        ru.setNumberText("7,5", for: "days")
        XCTAssertTrue(ru.canRun)
        XCTAssertEqual(ru.input, ["days": .double(7.5)])
        ru.setNumberText("7.5", for: "days")
        XCTAssertEqual(ru.input, ["days": .double(7.5)], "a dot works under every locale")

        for bad in ["", "1e400", "abc", "7 days", "nan", "inf"] {
            m.setNumberText(bad, for: "days")
            XCTAssertFalse(m.canRun, bad)
            XCTAssertNil(m.input["days"], "\(bad) is never sent")
        }
        m.setNumberText("", for: "days")
        XCTAssertEqual(m.fieldErrors["days"], "Days back is required")
        m.setNumberText("120", for: "days")
        XCTAssertEqual(m.fieldErrors["days"], "Days back must be at most 90")
        m.setNumberText("0", for: "days")
        XCTAssertEqual(m.fieldErrors["days"], "Days back must be at least 1")
        m.step("days", by: 1)
        XCTAssertEqual(m.number("days"), 1, "an empty or refused field steps from min")
        m.setNumberText(" 30 ", for: "days")
        XCTAssertTrue(m.canRun)
        XCTAssertEqual(m.input, ["days": .integer(30)])

        // Range messages write numbers as Go does, the same text as the Mac and the CLI.
        let big = model([StartFormField(key: "n", label: "Rows", type: .number, min: 0.00001, max: 1_000_000)])
        big.setNumberText("2000000", for: "n")
        XCTAssertEqual(big.fieldErrors["n"], "Rows must be at most 1e+06")
        big.setNumberText("0", for: "n")
        XCTAssertEqual(big.fieldErrors["n"], "Rows must be at least 1e-05")

        // An optional number left empty is not sent: the tower fills its default.
        let optional = model([StartFormField(key: "limit", label: "Limit", type: .number)])
        XCTAssertEqual(optional.numberText["limit"], "")
        XCTAssertTrue(optional.canRun)
        optional.setNumberText("abc", for: "limit")
        XCTAssertFalse(optional.canRun)
        optional.setNumberText("", for: "limit")
        XCTAssertTrue(optional.canRun)
        XCTAssertEqual(optional.input, [:])
    }

    /// A new sheet opens with the recipe's defaults (D10): a toggle without one is off, a field without one empty.
    func testNewSheetUsesDefaults() {
        let m = model([
            StartFormField(key: "project", label: "Project", type: .select, options: ["WT", "OPS"],
                           defaultValue: .string("WT"), required: true),
            StartFormField(key: "note", label: "Note", type: .textarea),
            StartFormField(key: "dry", label: "Only draft", type: .toggle, defaultValue: .bool(true)),
            StartFormField(key: "quiet", label: "Quiet", type: .toggle),
            Self.days
        ])
        XCTAssertEqual(m.input, ["project": .string("WT"), "dry": .bool(true), "quiet": .bool(false), "days": .integer(7)])
        XCTAssertTrue(m.canRun)
        XCTAssertEqual(m.text("note"), "")
        XCTAssertEqual(m.rawInput?.data, Data(#"{"days":7,"dry":true,"project":"WT","quiet":false}"#.utf8))
    }

    /// A one-line text takes a line break as a space; a textarea keeps it; past 4096 bytes Run is off.
    func testTextLimits() {
        let m = model([StartFormField(key: "title", label: "Title", type: .text),
                       StartFormField(key: "note", label: "Note", type: .textarea)])
        m.setText("one\ntwo\r\nthree\u{2028}four", for: "title")
        m.setText("one\ntwo", for: "note")
        XCTAssertEqual(m.input, ["title": .string("one two three four"), "note": .string("one\ntwo")])
        m.setText(String(repeating: "😀", count: 1024), for: "note")
        XCTAssertTrue(m.canRun, "4096 bytes of emoji fit")
        m.setText(String(repeating: "😀", count: 1024) + "a", for: "note")
        XCTAssertFalse(m.canRun)
        XCTAssertEqual(m.fieldErrors["note"], "Note is 4097 bytes; the limit is 4096")
    }

    /// Past the whole-form limit (Go's `MaxInputJSONBytes`) Run is off before send.
    func testWholeFormLimit() {
        let fields = (0..<5).map { StartFormField(key: "f\($0)", label: "F\($0)", type: .textarea) }
        let m = model(fields)
        for field in fields { m.setText(String(repeating: "a", count: 4000), for: field.key) }
        XCTAssertFalse(m.canRun)
        XCTAssertEqual(m.blockingMessage?.hasPrefix("the start form values are"), true)
    }

    /// The limit is measured on the bytes the relay carries (`RelayCoder` writes `/` as `\/`), which the hub's
    /// raw-size check sees: four textareas of 4000 slashes fit as text (16,000 bytes unescaped) but not on the wire.
    func testWholeFormLimitCountsWireBytes() throws {
        let fields = (0..<4).map { StartFormField(key: "f\($0)", label: "F\($0)", type: .textarea) }
        let m = model(fields)
        for field in fields { m.setText(String(repeating: "/", count: 4000), for: field.key) }
        let wire = try RelayCoder.makeEncoder().encode(m.input)
        XCTAssertGreaterThan(wire.count, StartFormSheetModel.maxValuesBytes)
        XCTAssertFalse(m.canRun)
        XCTAssertEqual(m.blockingMessage, "the start form values are \(wire.count) bytes; the limit is 16384")

        for field in fields { m.setText(String(repeating: "/", count: 2000), for: field.key) }
        XCTAssertTrue(m.canRun)
    }
}
