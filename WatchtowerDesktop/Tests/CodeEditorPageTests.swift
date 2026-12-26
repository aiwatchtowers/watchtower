import Foundation
import XCTest
@testable import WatchtowerDesktop

/// The Files pane's editor page is locked to the bundle: its web view never
/// navigates away from the editor, and the page's CSP allows no inline or
/// remote script, no eval and no network.
final class CodeEditorPageTests: XCTestCase {
    func testOnlyTheEditorPageInTheMainFrameIsAllowed() {
        XCTAssertTrue(CodeEditorSchemeHandler.allowsNavigation(to: CodeEditorSchemeHandler.pageURL, mainFrame: true))
    }

    func testEveryOtherNavigationIsCancelled() {
        let others = [
            "https://example.com/",
            "http://127.0.0.1:8080/index.html",
            "file:///tmp/index.html",
            "wtcode://editor/vs/loader.js",
            "wtcode://other/index.html",
            "about:blank",
            "javascript:alert(1)"
        ]
        for string in others {
            XCTAssertFalse(CodeEditorSchemeHandler.allowsNavigation(to: URL(string: string), mainFrame: true), string)
        }
        XCTAssertFalse(CodeEditorSchemeHandler.allowsNavigation(to: nil, mainFrame: true))
        // A subframe or a new window, even of the editor page itself.
        XCTAssertFalse(CodeEditorSchemeHandler.allowsNavigation(to: CodeEditorSchemeHandler.pageURL, mainFrame: false))
    }

    func testPageDeclaresAStrictContentSecurityPolicy() throws {
        // The Files pane's page and the Changes pane's diff page alike.
        for page in [Self.page, Self.page.deletingLastPathComponent().appendingPathComponent("diff.html")] {
            try assertStrictPolicy(page)
        }
    }

    private func assertStrictPolicy(_ page: URL) throws {
        let html = try String(contentsOf: page, encoding: .utf8)
        let policy = try XCTUnwrap(Self.contentSecurityPolicy(in: html), "\(page.lastPathComponent) has no CSP meta")
        let pairs = policy.split(separator: ";").compactMap { part -> (String, String)? in
            let words = part.split(separator: " ").map(String.init)
            guard let name = words.first else { return nil }
            return (name, words.dropFirst().joined(separator: " "))
        }
        let directives = Dictionary(pairs) { first, _ in first }
        XCTAssertEqual(directives["default-src"], "'none'", page.lastPathComponent)
        // 'wasm-unsafe-eval' lets the page compile the bundled Oniguruma
        // WebAssembly the TextMate highlighting runs on (board #738); it
        // allows no JavaScript eval.
        XCTAssertEqual(directives["script-src"], "'self' 'wasm-unsafe-eval'", page.lastPathComponent)
        XCTAssertEqual(directives["connect-src"], "'none'", page.lastPathComponent)
        XCTAssertEqual(directives["base-uri"], "'none'", page.lastPathComponent)
        for (name, value) in directives {
            XCTAssertFalse(value.contains("http"), "\(page.lastPathComponent): \(name) allows a remote origin: \(value)")
            XCTAssertFalse(value.contains("'unsafe-eval'"), "\(page.lastPathComponent): \(name) allows eval")
        }
    }

    func testPageHasNoInlineScript() throws {
        let html = try String(contentsOf: Self.page, encoding: .utf8)
        let scriptTag = try NSRegularExpression(pattern: "<script\\b[^>]*>")
        let matches = scriptTag.matches(in: html, range: NSRange(html.startIndex..., in: html))
        let scripts = matches.map { (html as NSString).substring(with: $0.range) }
        XCTAssertFalse(scripts.isEmpty)
        for tag in scripts {
            XCTAssertTrue(tag.contains("src="), "inline script: \(tag)")
        }
        let handlers = try NSRegularExpression(pattern: "<[^>]*\\son[a-z]+\\s*=", options: .caseInsensitive)
        XCTAssertNil(handlers.firstMatch(in: html, range: NSRange(html.startIndex..., in: html)), "an inline event handler")
    }

    // MARK: - Dictation: the page reports whether its focus takes text

    @MainActor
    func testFocusInTheEditorReportsEditable() async throws {
        let page = try await stubPage()
        try await page.run("wt.focus()")
        XCTAssertEqual(page.editable, [true], "once, although show() focuses it too")
    }

    @MainActor
    func testAReadOnlyEditorReportsNothing() async throws {
        let page = CodeEditorStubPage()
        addTeardownBlock { await page.close() }
        try await page.load(then: "wt.setReadOnly(true); wt.show(\(CodeEditorStubPage.file)); wt.focus()")
        XCTAssertEqual(page.editable, [])
    }

    @MainActor
    func testTurningReadOnlyWhileFocusedReportsOff() async throws {
        let page = try await stubPage()
        try await page.run("wt.setReadOnly(true)")
        XCTAssertEqual(page.editable, [true, false])
        try await page.run("wt.setReadOnly(false)")
        XCTAssertEqual(page.editable, [true, false, true], "unlocked with the focus still in it")
    }

    @MainActor
    func testBlurReportsOff() async throws {
        let page = try await stubPage()
        try await page.run("document.activeElement.blur()")
        XCTAssertEqual(page.editable, [true, false])
    }

    /// The last file closed: the focus may stay in an editor with nothing to type into.
    @MainActor
    func testAnEditorWithoutAFileReportsOff() async throws {
        let page = try await stubPage()
        try await page.run("wt.show(null)")
        XCTAssertEqual(page.editable, [true, false])
    }

    /// The mic's own popover takes the keyboard and gives it back: the mic
    /// must not go meanwhile. Whether the web view has the keyboard is the app's to know.
    @MainActor
    func testThePageLosingTheKeyboardKeepsTheReport() async throws {
        let page = try await stubPage()
        try await page.loseTheKeyboard()
        XCTAssertEqual(page.editable, [true])
    }

    /// Monaco's find field takes text too, also over a read-only file.
    @MainActor
    func testOnlyAFieldThatTakesTextCounts() async throws {
        let page = try await stubPage()
        try await page.run("document.activeElement.blur()")
        for (html, takesText) in [
            ("<textarea></textarea>", true), ("<input>", true), ("<div contenteditable='true'>x</div>", true),
            ("<textarea readonly></textarea>", false), ("<input readonly>", false),
            ("<input type='checkbox'>", false), ("<input type='password'>", false), ("<button>x</button>", false)
        ] {
            let before = page.editable.count
            try await page.run("""
            document.getElementById("missing").style.display = "block";
            document.getElementById("missing").innerHTML = "\(html)";
            document.getElementById("missing").firstChild.focus();
            document.activeElement.blur()
            """)
            XCTAssertEqual(Array(page.editable.dropFirst(before)), takesText ? [true, false] : [], html)
        }
    }

    @MainActor
    private func stubPage() async throws -> CodeEditorStubPage {
        let page = CodeEditorStubPage()
        addTeardownBlock { await page.close() }
        try await page.load(then: "wt.show(\(CodeEditorStubPage.file))")
        return page
    }

    private static let page = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .appendingPathComponent("Sources/CodeEditorWeb/index.html")

    private static func contentSecurityPolicy(in html: String) -> String? {
        let pattern = "<meta\\s+http-equiv=\"Content-Security-Policy\"\\s+content=\"([^\"]*)\""
        guard let regex = try? NSRegularExpression(pattern: pattern),
              let match = regex.firstMatch(in: html, range: NSRange(html.startIndex..., in: html)),
              let range = Range(match.range(at: 1), in: html) else { return nil }
        return String(html[range])
    }
}
