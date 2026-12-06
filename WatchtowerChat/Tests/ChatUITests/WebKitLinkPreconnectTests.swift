import ChatUI
import WebKit
import XCTest

/// #1203: the sandboxed html views turn WebKit's link preconnect off; this
/// pins that the WebKit in use still has the feature and the switch holds.
@MainActor
final class WebKitLinkPreconnectTests: XCTestCase {
    func testDisableTurnsLinkPreconnectOffAndBackOn() {
        let preferences = WKPreferences()
        XCTAssertNil(WebKitLinkPreconnect.disable(in: preferences))
        XCTAssertNil(WebKitLinkPreconnect.setEnabled(true, in: preferences))
        XCTAssertNil(WebKitLinkPreconnect.disable(in: preferences))
    }

    func testAMissingFeatureIsNamed() {
        XCTAssertEqual(
            WebKitLinkPreconnect.disable(in: WKPreferences(), featureKey: "NoSuchFeature"),
            "WebKit has no NoSuchFeature feature"
        )
    }
}
