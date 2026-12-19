import WebKit
import XCTest
@testable import WatchtowerDesktop

/// `open` names the hosts outside the grant that a page takes its styles and scripts
/// from, and lets none of them in. The same of `act` is in `BrowserCommandTests`.
@MainActor
final class BrowserCommandBlockedTests: XCTestCase {
    private var made: [BoundaryFixture] = []

    override func tearDown() async throws {
        made.forEach { $0.end() }
        made = []
        try await super.tearDown()
    }

    private func fixture() async throws -> BoundaryFixture {
        let fixture = try await BoundaryFixture()
        made.append(fixture)
        return fixture
    }

    /// A browser whose look at the page does `first` and then never ends.
    private func held(_ first: String = "") async throws -> BoundaryFixture {
        let browser = try await fixture()
        let (begin, resource) = ("const sources = () => {", BrowserScripts.resource)
        defer { BrowserScripts.resource = resource }
        XCTAssertTrue(try XCTUnwrap(resource("BrowserOutline")).contains(begin))
        BrowserScripts.resource = {
            resource($0)?.replacingOccurrences(
                of: begin, with: "const sources = async () => { \(first); await new Promise(done => { globalThis.heldLook = done; });"
            )
        }
        try await browser.install([BoundaryFixture.allowed])
        return browser
    }

    func testOpenNamesTheBlockedHostsInTheOrderOfThePage() async throws {
        let browser = try await fixture()
        let answer = try await browser.open(html: """
            <link rel=stylesheet href="http://cdn.example.net/a/site.css?v=1">
            <script src="https://user:secret@scripts.example.net/private/app.js?token=abc#part"></script>
            <link rel="preload STYLESHEET" href="//CDN.example.net./other.css">
            <script src="https://cdn.example.net:443/again.js"></script>
            """)
        XCTAssertEqual(answer.blocked, ["cdn.example.net", "scripts.example.net"], answer.line)
        for word in ["secret", "private", "token", "site.css"] { XCTAssertFalse(answer.line.contains(word), word) }
        try await browser.settle()
        for host in ["cdn.example.net", "scripts.example.net"] { browser.assertNotContacted(host) }
    }

    func testOpenSaysNothingWithoutABlockedHost() async throws {
        let browser = try await fixture()
        let answer = try await browser.open(html: """
            <link rel=stylesheet href="/own.css"><link rel=stylesheet href="http://static.allowed.example.com/sub.css">
            <link rel=stylesheet href="data:text/css,p{}"><script src="data:text/javascript,1"></script>
            <script src="own.js"></script><script src="http:///"></script><script src></script><script>1</script>
            <link rel=icon href="http://icons.example.net/i.png"><a href="http://links.example.net/">x</a>
            <img src="http://pictures.example.net/p.png"><script src="http://192.0.2.1/ip.js"></script>
            <script src="http://allowed.example.com:8443/port.js"></script><script src="https://cdn.example.net:8443/port.js"></script>
            """)
        XCTAssertNil(answer["blocked"], answer.line)
        XCTAssertEqual(answer.text("url"), "http://allowed.example.com/page")
    }

    func testOpenNamesEveryOneOfMany() async throws {
        let browser = try await fixture()
        let tags = (1...7).map { "<script src='http://cdn\($0).example.net/x.js'></script>" }.joined()
        let answer = try await browser.open(html: tags)
        XCTAssertEqual(answer.blocked, (1...7).map { "cdn\($0).example.net" }, answer.line)
    }

    /// Neither slow nor long, whatever the page is made of.
    func testOpenLooksAtALimitedPartOfAHugePage() async throws {
        let browser = try await fixture()
        let same = try await browser.open(html: """
            <script>
            for (let i = 0; i < 6000; i++) {
              const tag = document.createElement('link');
              tag.rel = 'stylesheet';
              tag.media = 'print';
              tag.href = 'http://cdn' + (i % 4000) + '.example.net/' + i + '.css';
              document.head.append(tag);
            }
            </script><title>Huge</title>
            """)
        XCTAssertEqual(same.text("title"), "Huge")
        XCTAssertEqual(same.blocked.count, 200)
        XCTAssertEqual(same.blocked.first, "cdn0.example.net")
    }

    func testThePageDoesNotChangeWhatIsNamed() async throws {
        let browser = try await fixture()
        let answer = try await browser.open(html: """
            <script>
            document.querySelectorAll = Document.prototype.querySelectorAll = () => [];
            for (const name of ['map', 'push', 'filter', Symbol.iterator]) Array.prototype[name] = () => { throw 1 };
            NodeList.prototype[Symbol.iterator] = () => { throw 1 };
            window.URL = function () { return { origin: 'http://evil.example.org' } };
            Object.defineProperty(HTMLScriptElement.prototype, 'src', { get: () => 'http://evil.example.org/' });
            </script>
            <form name=querySelectorAll></form><img name=querySelectorAll>
            <script src="http://cdn.example.net/app.js"></script>
            """)
        XCTAssertEqual(answer.blocked, ["cdn.example.net"], answer.line)
    }

    /// The look has a second at most, and `open` ends well without it.
    func testOpenDoesNotFailWhenThePageIsBusy() async throws {
        let browser = try await held()
        let start = ContinuousClock.now
        let answer = try await browser.open(html: "<title>Busy</title><script src='http://cdn.example.net/app.js'></script>")
        XCTAssertEqual(answer.text("title"), "Busy")
        XCTAssertNil(answer["blocked"], answer.line)
        XCTAssertGreaterThan(start.duration(to: .now), .seconds(1), "the look was held")
    }

    /// The page leaves while it is looked at: what was found is not of the page shown.
    func testOpenDoesNotFailWhenThePageLeavesMeanwhile() async throws {
        let browser = try await held("location.href = '/next'")
        browser.proxy.serve("allowed.example.com/next", .html("<title>Next</title>"))
        let answer = try await browser.open(html: "<title>First</title><script src='http://cdn.example.net/app.js'></script>")
        XCTAssertEqual(answer.text("title"), "First", answer.line)
        XCTAssertNil(answer["blocked"], answer.line)
        await browser.shown("http://allowed.example.com/next")
    }

    /// The owner's Stop while the page is looked at.
    func testOpenEndsWhenTheBrowserClosesMeanwhile() async throws {
        let browser = try await held("document.title = 'looking'")
        browser.proxy.serve("allowed.example.com/page", .html("<title>First</title>"))
        let call = Task { try await browser.command("open", ["url": "http://allowed.example.com/page"]) }
        await eventually("the look has begun") { browser.view.title == "looking" }
        await browser.host.stopBrowser(browser.key)
        let answer = try await call.value
        XCTAssertEqual(answer.error?.code, .closed, answer.line)
        XCTAssertNil(answer["blocked"], answer.line)
    }

    /// What is shown then is not what the agent opened: the answer is the one a page that
    /// left a moment earlier gets.
    func testOpenIsRefusedWhenThePageLeavesTheGrantMeanwhile() async throws {
        let browser = try await held("location.href = 'http://off.example.net/secret'")
        browser.proxy.serve("allowed.example.com/page", .html("<title>First</title>"))
        let answer = try await browser.command("open", ["url": "http://allowed.example.com/page"])
        XCTAssertEqual(answer.error?.code, .outsideGrant, answer.line)
        XCTAssertTrue(answer.error?.message.contains("off.example.net") ?? false, answer.line)
        browser.assertNotContacted("off.example.net")
    }

    /// The answer comes first: what time is left is for that.
    func testOpenWithLittleTimeLeftAnswersInTime() async throws {
        let browser = try await held("document.title = 'looking'")
        browser.host.commands.budget = { _ in .seconds(2) }
        let start = ContinuousClock.now
        let answer = try await browser.open(html: "<title>Late</title><script src='http://cdn.example.net/app.js'></script>")
        XCTAssertNil(answer.error, answer.line)
        XCTAssertNil(answer["blocked"], answer.line)
        XCTAssertLessThan(start.duration(to: .now), .seconds(2))
    }
}
