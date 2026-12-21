import XCTest
@testable import WatchtowerDesktop

/// The cases of Go's allowlist tests (`internal/agentbrowser/session_test.go`).
final class BrowserDomainTests: XCTestCase {
    func testAllowed() {
        let domains = ["example.com", "xn--bcher-kva.example.net"]
        for host in ["example.com", "EXAMPLE.com.", "a.b.example.com", "b\u{FC}cher.example.net", "BÜCHER.example.net",
                     "example\u{3002}com", "x_y.example.com"] {
            XCTAssertTrue(BrowserDomain.allowed(host, in: domains), host)
        }
        for host in ["", ".", "com", "notexample.com", "example.com.evil.net", "example.com..", ".example.com", "a..example.com",
                     "example.org", "xn--b\u{FC}cher-kva.example.net", "a b.example.com", "a%2eexample.com", "evil.net/.example.com"] {
            XCTAssertFalse(BrowserDomain.allowed(host, in: domains), host)
        }
        XCTAssertFalse(BrowserDomain.allowed("example.com", in: []))
        XCTAssertFalse(BrowserDomain.allowed("example.com", in: [""]))
    }

    private struct CookieCase: Decodable {
        let name: String
        let cookieDomain: String
        let granted: [String]
        let sent: Bool

        enum CodingKeys: String, CodingKey {
            case name = "case", cookieDomain = "cookie_domain", granted, sent
        }
    }

    /// The very cases of Go's `TestCookieFor_SharedFixture`: what the CLI sends, the
    /// app puts into the browser, and nothing else.
    func testTakesTheCookiesGoSends() throws {
        var root = URL(fileURLWithPath: #filePath)
        for _ in 1...4 { root.deleteLastPathComponent() }
        let file = root.appendingPathComponent("internal/agentbrowser/testdata/cookie_domains.json")
        let cases = try JSONDecoder().decode([CookieCase].self, from: Data(contentsOf: file))
        XCTAssertGreaterThanOrEqual(cases.count, 20)
        for item in cases {
            XCTAssertEqual(BrowserDomain.takesCookie(item.cookieDomain, in: item.granted), item.sent, item.name)
        }
    }

    func testNormalized() {
        for (raw, host) in ["Login.Example.com.": "login.example.com", "acme.github.io": "acme.github.io",
                            "b\u{FC}cher.example.com": "xn--bcher-kva.example.com", "fa\u{DF}.example.com": "xn--fa-hia.example.com"] {
            XCTAssertEqual(BrowserDomain.normalized(raw), host)
        }
        // IP addresses in every spelling, single labels, public suffixes.
        for raw in ["192.0.2.1", "[2001:db8::1]", "2001:db8::1", "3221225985", "0xc0000201", "0xc0.0.2.1", "192.0.2.0x1",
                    "example.1", "localhost", "com", "co.uk", "github.io", "GitHub.io.", "", "a..example.com"] {
            XCTAssertNil(BrowserDomain.normalized(raw), raw)
        }
    }
}
