import Foundation

/// Hosts the way Go reads them: `key` is its `BrowserDomain`, `normalized` its
/// `grantDomain`, `allowed` its `DomainAllowed`. A grant is checked by Go when
/// the owner answers and matched here when a page loads, so both must read one
/// spelling alike.
enum BrowserDomain {
    /// The spelling a browser gives a host: one trailing dot off, IDNA, lower
    /// case. Nil for what is no host.
    static func key(_ raw: String) -> String? {
        // The full stops IDNA reads as a dot. Before it, so that no label it
        // empties can pass for the root.
        var host = String(raw.map { "\u{3002}\u{FF0E}\u{FF61}".contains($0) ? "." : $0 })
        if host.hasSuffix(".") { host.removeLast() }
        let labels = host.split(separator: ".", omittingEmptySubsequences: false)
        for label in labels {
            // "xn--" with more than ASCII would alias the label it encodes.
            if label.isEmpty || (label.lowercased().hasPrefix("xn--") && !label.allSatisfy(\.isASCII)) { return nil }
        }
        if !host.allSatisfy(\.isASCII) {
            var parts = URLComponents()
            parts.host = host
            guard let encoded = parts.encodedHost else { return nil }
            host = encoded
        }
        host = host.lowercased()
        let encoded = host.split(separator: ".", omittingEmptySubsequences: false)
        guard encoded.count == labels.count, !encoded.contains(where: \.isEmpty),
              host.utf8.allSatisfy({ isHostByte($0) }) else { return nil }
        return host
    }

    /// `key` of a host that may be granted. Nil for an IP address in any
    /// spelling, a single label and a public suffix (`co.uk`, `github.io`).
    static func normalized(_ host: String) -> String? {
        guard let key = key(host), key.contains("."), let last = key.split(separator: ".").last else { return nil }
        // A browser reads a host whose last label is a number as an IPv4 address.
        if last.allSatisfy(\.isNumber) || last.hasPrefix("0x") { return nil }
        guard let isPublicSuffix, !isPublicSuffix(key) else { return nil }
        return key
    }

    /// Whether `host` is one of `domains` or under one.
    static func allowed(_ host: String, in domains: [String]) -> Bool {
        guard let host = key(host) else { return false }
        return domains.contains { !$0.isEmpty && (host == $0 || host.hasSuffix("." + $0)) }
    }

    /// Go's `cookieFor`: whether a cookie goes to a host of `domains` or under one. A
    /// parent's goes there only when it is a domain cookie (".example.com"), and never
    /// one of a public suffix.
    static func takesCookie(_ cookieDomain: String, in domains: [String]) -> Bool {
        let isHostOnly = !cookieDomain.hasPrefix(".")
        guard let host = key(isHostOnly ? cookieDomain : String(cookieDomain.dropFirst())) else { return false }
        if allowed(host, in: domains) { return true }
        guard !isHostOnly, let parent = normalized(host) else { return false }
        return domains.contains { $0.hasSuffix("." + parent) }
    }

    private static func isHostByte(_ byte: UInt8) -> Bool {
        switch byte {
        case UInt8(ascii: "a")...UInt8(ascii: "z"), UInt8(ascii: "0")...UInt8(ascii: "9"),
             UInt8(ascii: "."), UInt8(ascii: "-"), UInt8(ascii: "_"): true
        default: false
        }
    }

    /// The system's public suffix list, its private section included (no public
    /// API). Nil when this macOS has none: then nothing can be allowed.
    private static let isPublicSuffix: ((String) -> Bool)? = {
        guard let symbol = dlsym(UnsafeMutableRawPointer(bitPattern: -2), "_CFHostIsDomainTopLevel") else { return nil }
        typealias Check = @convention(c) (CFString) -> DarwinBoolean
        let check = unsafeBitCast(symbol, to: Check.self)
        return { check($0 as CFString).boolValue }
    }()
}
