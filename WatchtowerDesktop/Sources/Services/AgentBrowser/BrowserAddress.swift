import Foundation

/// Which addresses are public sites: those a page may load from without a grant.
/// The content rules (`BrowserRules.json`) say the same for each request;
/// `testRulesAndAddressAgree` holds the two together.
///
/// Known limit: a public name that resolves to a private address is not told apart.
enum BrowserAddress {
    /// Names of this Mac and of its own network, with all that is under them.
    static let closedNames = ["localhost", "local", "internal", "lan", "home", "home.arpa"]

    /// Whether `url` is one of the web (sockets included), on the default port of its
    /// scheme, with a host of two labels or more that is no IP address and no closed name.
    static func isPublic(_ url: URL) -> Bool {
        guard ["http", "https", "ws", "wss"].contains(url.scheme?.lowercased()), !hasOtherPort(url),
              // Not percent-encoded, a name in other letters is in its "xn--" spelling.
              let host = url.host(percentEncoded: false).flatMap(BrowserDomain.key) else { return false }
        // A browser reads a host whose last label is a number as an IPv4 address.
        guard host.contains("."), let first = host.split(separator: ".").last?.first, first.isLetter else { return false }
        return !closedNames.contains { host == $0 || host.hasSuffix("." + $0) }
    }

    /// Whether `url` names a port that is not its scheme's own. WebKit drops that
    /// one from an address, but `BrowserBoundary.load` gets it as it was written.
    static func hasOtherPort(_ url: URL) -> Bool {
        guard let port = url.port else { return false }
        return port != (["https", "wss"].contains(url.scheme?.lowercased()) ? 443 : 80)
    }
}
