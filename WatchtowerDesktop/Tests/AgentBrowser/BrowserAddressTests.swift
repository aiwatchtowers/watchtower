import WebKit
import XCTest
@testable import WatchtowerDesktop

/// BROWSER-02: what is a public address, said twice: by `BrowserAddress` for a
/// document, by the content rules for every request.
@MainActor
final class BrowserAddressTests: XCTestCase {
    private var proxy: BrowserProxy!

    private struct Row {
        let address: String
        let isPublic: Bool
        /// WebKit sends an image request for it through the proxy when nothing stops it.
        /// It never sends one for this Mac itself: `testNothingReachesThisMac` is for those.
        var isSent = true
    }

    private static let table: [Row] = [
        Row(address: "https://example.net/", isPublic: true),
        Row(address: "http://cdn.example.net/a?b=c", isPublic: true),
        Row(address: "wss://live.example.net/", isPublic: true, isSent: false),
        Row(address: "https://example.net:443/", isPublic: true),
        Row(address: "http://example.net:80/", isPublic: true),
        Row(address: "https://Example.NET./", isPublic: true),
        Row(address: "https://xn--e1afmkfd.xn--p1ai/", isPublic: true),
        Row(address: "https://пример.рф/", isPublic: true),
        Row(address: "https://user:pw@example.net/", isPublic: true),
        Row(address: "https://10.0.0.1:80@example.net/", isPublic: true),
        Row(address: "https://localhost:80@example.net/", isPublic: true),
        Row(address: "https://localhost.example.net/", isPublic: true),
        Row(address: "https://internal.example.net/", isPublic: true),

        Row(address: "http://localhost/", isPublic: false, isSent: false),
        Row(address: "http://a.localhost/", isPublic: false),
        Row(address: "http://nas/", isPublic: false),
        Row(address: "https://example.net:8443/", isPublic: false),
        // WebKit itself refuses the port of another protocol.
        Row(address: "http://example.net:22/", isPublic: false, isSent: false),
        Row(address: "http://127.0.0.1/", isPublic: false, isSent: false),
        Row(address: "http://127.0.0.1./", isPublic: false, isSent: false),
        Row(address: "http://0x7f.1/", isPublic: false, isSent: false),
        Row(address: "http://2130706433/", isPublic: false, isSent: false),
        Row(address: "http://[::1]/", isPublic: false, isSent: false),
        Row(address: "https://example.com@10.0.0.1/", isPublic: false),
        Row(address: "http://printer.local/", isPublic: false),
        Row(address: "http://wiki.corp.internal/", isPublic: false),
        Row(address: "http://a.lan/", isPublic: false),
        Row(address: "http://a.home/", isPublic: false),
        Row(address: "http://a.home.arpa/", isPublic: false),
        Row(address: "http://home.arpa/", isPublic: false),
        Row(address: "http://home.arpa./", isPublic: false),
        Row(address: "ftp://example.net/", isPublic: false, isSent: false),
        Row(address: "file:///etc/hosts", isPublic: false, isSent: false)
    ]

    override func setUp() async throws {
        proxy = try BrowserProxy()
        let proxy = try XCTUnwrap(proxy)
        try await ending("the proxy's start") { await proxy.start() }
    }

    override func tearDown() async throws {
        proxy.stop()
        proxy = nil
    }

    func testRulesAndAddressAgree() async throws {
        let list = try await BrowserRules.compile("grant-0-\(UUID().uuidString)", [])
        let rules = try Self.rules()
        for row in Self.table {
            let url = try XCTUnwrap(URL(string: row.address), row.address)
            XCTAssertEqual(BrowserAddress.isPublic(url), row.isPublic, "BrowserAddress: \(row.address)")

            // A new page for each, with connections of its own.
            let ruled = try await page(under: list)
            // The rules see an address as WebKit spells it.
            let spelled = try await text("return new URL(address).href", row.address, in: ruled)
            XCTAssertEqual(try Self.letsIn(spelled, rules), row.isPublic, "the filters: \(row.address)")

            guard row.isSent else { continue }
            let isReached = try await reaches(row.address, from: ruled)
            XCTAssertEqual(isReached, row.isPublic, "the page: \(row.address)")
            // Without the rules it is reached, so they are what stops it.
            let isReachable = try await reaches(row.address, from: page(under: nil))
            XCTAssertTrue(isReachable, "without rules: \(row.address)")
        }
    }

    /// Requests for this Mac itself, to the port the proxy listens on: they go past the
    /// proxy and arrive at it. The rules stop them, and not only for their port.
    func testNothingReachesThisMac() async throws {
        let port = try XCTUnwrap(proxy.port)
        let real = try await BrowserRules.compile("grant-0-\(UUID().uuidString)", [])
        let anyPort = try await Self.rulesForAnyPort()
        for name in ["localhost", "127.0.0.1"] {
            for (label, list) in [("free", nil), ("real", real), ("anyport", anyPort)] {
                let mac = "\(name):\(port)/\(label)"
                let site = "cdn.example.net/\(name)-\(label)"
                let otherPort = "cdn.example.net:8443/\(name)-\(label)"
                for kind in ["image", "frame"] { proxy.serve("\(site)-\(kind)", .redirect("http://\(mac)-\(kind)-redirect")) }
                let view = try await page(under: list, """
                    <img src='http://\(mac)-image'><iframe src='http://\(mac)-frame'></iframe>
                    <img src='http://\(site)-image'><iframe src='http://\(site)-frame'></iframe><img src='http://\(otherPort)'>
                    <script>
                    const socket = new WebSocket('ws://\(mac)-socket');
                    Promise.all([
                        fetch('http://\(mac)-fetch').catch(() => 0),
                        new Promise(done => { socket.onopen = socket.onerror = done })
                    ]).then(() => { document.title = 'ended' });
                    </script>
                    """)
                // The images and the frames have ended with the loading of the page.
                await eventually("the fetch and the socket end") { view.title == "ended" }
                for kind in ["image", "frame"] {
                    XCTAssertTrue(proxy.requests.contains("GET \(site)-\(kind)"), "\(site)-\(kind): \(proxy.log)")
                }
                for kind in ["image", "frame", "fetch", "socket", "image-redirect", "frame-redirect"] {
                    XCTAssertEqual(proxy.requests.contains("GET \(mac)-\(kind)"), list == nil, "\(mac)-\(kind): \(proxy.log)")
                }
                // The copy does let another port in.
                XCTAssertEqual(proxy.requests.contains("GET \(otherPort)"), label != "real", "\(otherPort): \(proxy.log)")
            }
        }
    }

    /// The rules as they are, but for any port.
    private static func rulesForAnyPort() async throws -> WKContentRuleList {
        let end = #"\.?/"#
        var changed = 0
        let rules = try ruleObjects().map { rule in
            guard let filter = rule["trigger"]?["url-filter"] as? String, filter.hasSuffix(end) else { return rule }
            changed += 1
            var rule = rule
            rule["trigger"]?["url-filter"] = filter.dropLast(end.count) + #"\.?(:[0-9]+)?/"#
            return rule
        }
        XCTAssertEqual(changed, 2 + BrowserAddress.closedNames.count, "the public sites and each closed name")
        let json = try XCTUnwrap(String(data: JSONSerialization.data(withJSONObject: rules), encoding: .utf8))
        let store = try XCTUnwrap(WKContentRuleListStore.default())
        // Not a grant's name: `BrowserRules.clean` of another test process deletes those.
        let identifier = "any-port-\(UUID().uuidString)"
        let list = try await store.compileContentRuleList(forIdentifier: identifier, encodedContentRuleList: json)
        try await store.removeContentRuleList(forIdentifier: identifier)
        return try XCTUnwrap(list)
    }

    // MARK: - A page

    private func page(under rules: WKContentRuleList?, _ html: String = "<p>x</p>") async throws -> WKWebView {
        let configuration = WKWebViewConfiguration()
        configuration.websiteDataStore = proxy.dataStore()
        if let rules { configuration.userContentController.add(rules) }
        let view = WKWebView(frame: .zero, configuration: configuration)
        view.loadHTMLString(html, baseURL: try BoundaryFixture.url("http://page.example.com/"))
        await eventually("the page is shown") { view.url?.host() == "page.example.com" && !view.isLoading }
        return view
    }

    /// Whether an image of `address` gets as far as the proxy. One the rules refuse ends
    /// at once; one over https may wait for an answer the proxy does not give.
    private func reaches(_ address: String, from view: WKWebView) async throws -> Bool {
        let target = try await text("""
            const url = new URL(address);
            return url.hostname.replace(/\\.$/, '') + '|' + (url.port || (url.protocol === 'https:' ? 443 : 80))
            """, address, in: view).split(separator: "|")
        let tunnels = ["CONNECT \(target[0]):\(target[1])", "CONNECT \(target[0]).:\(target[1])"]
        let before = proxy.log.count
        func isAskedFor() -> Bool { proxy.log.dropFirst(before).contains(where: tunnels.contains) }
        _ = try await text("""
            document.title = 'asked';
            globalThis.image = new Image();
            image.onload = image.onerror = () => { document.title = 'ended' };
            image.src = address;
            return ''
            """, address, in: view)
        await eventually("\(address) is asked for or refused") { isAskedFor() || view.title == "ended" }
        return isAskedFor()
    }

    private func text(_ body: String, _ address: String, in view: WKWebView) async throws -> String {
        let found = try await view.callAsyncJavaScript(body, arguments: ["address": address], contentWorld: .page)
        return try XCTUnwrap(found as? String)
    }

    // MARK: - The filters by themselves

    private typealias Rule = (filter: NSRegularExpression, blocks: Bool)

    private static func rules() throws -> [Rule] {
        try ruleObjects().map {
            let filter = try XCTUnwrap($0["trigger"]?["url-filter"] as? String)
            // WebKit's filters do not tell cases apart either.
            return (try NSRegularExpression(pattern: filter, options: .caseInsensitive), $0["action"]?["type"] as? String == "block")
        }
    }

    private static func ruleObjects() throws -> [[String: [String: Any]]] {
        let json = try XCTUnwrap(BrowserRules.json([], blockMedia: false))
        return try XCTUnwrap(JSONSerialization.jsonObject(with: Data(json.utf8)) as? [[String: [String: Any]]])
    }

    /// The last rule that matches decides.
    private static func letsIn(_ address: String, _ rules: [Rule]) throws -> Bool {
        let range = NSRange(address.startIndex..., in: address)
        let last = try XCTUnwrap(rules.last { $0.filter.firstMatch(in: address, range: range) != nil }, address)
        return !last.blocks
    }
}
