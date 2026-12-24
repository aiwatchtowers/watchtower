import Foundation
import JavaScriptCore
import WatchtowerCore
import XCTest

/// The welcome tour's bridge in pure code: what the page posts to the app
/// (`WelcomeTourMessage.parse`) and the data the app hands the page
/// (`WelcomeTourInjected` and its document-start script).
final class WelcomeTourMessageTests: XCTestCase {
    // MARK: - parse

    func testParseReady() {
        XCTAssertEqual(WelcomeTourMessage.parse(["type": "ready"]), .ready)
        XCTAssertEqual(WelcomeTourMessage.parse(["type": "close"]), .close)
    }

    func testParseOpenRejectsOddIds() {
        XCTAssertEqual(WelcomeTourMessage.parse(["type": "open", "module": "people-memory"]), .open(module: "people-memory"))
        for odd in ["../x", "", "Inbox", "inbox1", "in box", "inbox/", "a\nb"] {
            XCTAssertNil(WelcomeTourMessage.parse(["type": "open", "module": odd]), odd)
        }
        XCTAssertNil(WelcomeTourMessage.parse(["type": "open"]), "an open without a module")
        XCTAssertNil(WelcomeTourMessage.parse(["type": "open", "module": 3]), "a module that is not a string")
    }

    func testParseUnknownTypeIsNil() {
        XCTAssertNil(WelcomeTourMessage.parse(["type": "navigate", "url": "https://example.com"]))
        XCTAssertNil(WelcomeTourMessage.parse(["kind": "ready"]))
        XCTAssertNil(WelcomeTourMessage.parse("ready"))
        XCTAssertNil(WelcomeTourMessage.parse(["type": 1]))
        XCTAssertNil(WelcomeTourMessage.parse(NSNull()))
    }

    func testParseError() {
        XCTAssertEqual(WelcomeTourMessage.parse(["type": "error", "message": "boom"]), .error("boom"))
        XCTAssertNil(WelcomeTourMessage.parse(["type": "error"]), "an error without its message")
    }

    func testParseMode() {
        XCTAssertEqual(WelcomeTourMessage.parse(["type": "mode", "mode": "explore"]), .mode(.explore))
        XCTAssertEqual(WelcomeTourMessage.parse(["type": "mode", "mode": "where"]), .mode(.whereItRuns))
        XCTAssertEqual(WelcomeTourMessage.parse(["type": "mode", "mode": "flows"]), .mode(.flows))
    }

    func testParseModeRejectsUnknown() {
        XCTAssertNil(WelcomeTourMessage.parse(["type": "mode", "mode": "whereItRuns"]))
        XCTAssertNil(WelcomeTourMessage.parse(["type": "mode", "mode": "FLOWS"]))
        XCTAssertNil(WelcomeTourMessage.parse(["type": "mode"]))
    }

    // MARK: - injected data

    /// The page receives each data file in its own shape (a null in a file
    /// arrives as an absent key, which the page reads the same way).
    func testInjectedDataHasTheFilesShapes() throws {
        let folder = Self.dataFolder()
        let bundle = try WelcomeTourData.load(from: folder)
        let injected = WelcomeTourInjected(bundle: bundle, hidden: [WelcomeTourHiddenModule(id: "automations", reason: "Off.")])
        let encoded = try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(injected)) as? [String: Any])
        XCTAssertEqual(Set(encoded.keys), ["catalog", "io", "stories", "where", "hidden"])
        for (key, file) in [("catalog", "catalog"), ("io", "module-io"), ("stories", "stories"), ("where", "where")] {
            let onDisk = try JSONSerialization.jsonObject(with: Data(contentsOf: folder.appendingPathComponent(file + ".json")))
            XCTAssertEqual(Self.withoutNulls(encoded[key] as Any) as? NSObject, Self.withoutNulls(onDisk) as? NSObject, file)
        }
        XCTAssertEqual(encoded["hidden"] as? [[String: String]], [["id": "automations", "reason": "Off."]])
    }

    /// The script hands any text through unchanged: no quote, backslash,
    /// `</script>` or line separator in the data can end the literal.
    func testDocumentStartScriptCarriesHostileTextIntact() throws {
        let bundle = try WelcomeTourData.load(from: Self.dataFolder())
        let hostile = "\"); window.hacked = 1; (\" ' ` ${1} </script><script>window.hacked=2</script> \\ \u{2028}\u{2029} \u{0} é 🛰"
        let injected = WelcomeTourInjected(bundle: bundle, hidden: [WelcomeTourHiddenModule(id: "inbox", reason: hostile)])
        let script = try injected.documentStartScript()

        let context = try XCTUnwrap(JSContext())
        var thrown: String?
        context.exceptionHandler = { _, value in thrown = value?.toString() }
        context.evaluateScript("var window = this;")
        context.evaluateScript(script)
        XCTAssertNil(thrown)
        XCTAssertTrue(context.evaluateScript("typeof window.hacked").toString() == "undefined")
        XCTAssertEqual(context.evaluateScript("window.WT_DATA.hidden[0].reason").toString(), hostile)
        XCTAssertEqual(context.evaluateScript("window.WT_DATA.hidden[0].id").toString(), "inbox")
        XCTAssertEqual(
            context.evaluateScript("window.WT_DATA.catalog.modules.length").toInt32(), Int32(bundle.modules.count)
        )
    }

    // MARK: - Helpers

    /// `Sources/WelcomeTourWeb/data`, found from this file's place in the repo.
    private static func dataFolder() -> URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .appendingPathComponent("Sources/WelcomeTourWeb/data")
    }

    private static func withoutNulls(_ value: Any) -> Any {
        switch value {
        case let object as [String: Any]:
            return object.filter { !($0.value is NSNull) }.mapValues(withoutNulls)
        case let array as [Any]:
            return array.map(withoutNulls)
        default:
            return value
        }
    }
}
