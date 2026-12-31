import Foundation

/// In-app links the help answer uses to open a screen: `watchtower-nav://<screen>`.
public enum NavLink {
    public static let scheme = "watchtower-nav"

    public static func url(_ raw: String) -> URL {
        URL(string: "\(scheme)://\(raw)") ?? URL(fileURLWithPath: "/")
    }

    /// The screen raw value, only when the URL is a nav link to an allowed screen.
    public static func destination(from url: URL, allowed: Set<String>) -> String? {
        guard url.scheme == scheme, let host = url.host, allowed.contains(host) else { return nil }
        return host
    }

    /// The screen of a chat's Set Up Inbox button. No sidebar tab has this
    /// name, so `destination(from:allowed:)` refuses it like any unknown one.
    public static let inboxSetupHost = "inbox-setup"
    /// Counted in Unicode scalars: a pile of marks on one letter is not one.
    static let inboxSetupWordsLimit = 1000

    /// The words of a `watchtower-nav://inbox-setup?words=…` link, cleaned
    /// for the setup's field; "" without any. Nil for every other link, and
    /// for this one with anything else in it. A model writes the words, maybe
    /// after reading somebody else's text, so nothing the owner cannot see
    /// reaches the field.
    public static func inboxSetupWords(from url: URL) -> String? {
        guard let parts = URLComponents(url: url, resolvingAgainstBaseURL: false),
              parts.scheme == scheme, parts.host == inboxSetupHost, parts.path.isEmpty,
              parts.fragment == nil, parts.user == nil, parts.password == nil, parts.port == nil else { return nil }
        let items = parts.percentEncodedQueryItems ?? []
        guard let item = items.first else { return "" }
        guard items.count == 1, item.name == "words",
              let words = (item.value ?? "").removingPercentEncoding else { return nil }
        return cleaned(words)
    }

    private static func cleaned(_ words: String) -> String {
        var visible = String.UnicodeScalarView()
        for character in words {
            // "\r\n" is one character: one space.
            if character.isNewline || character == "\t" {
                visible.append(" ")
            } else {
                visible.append(contentsOf: character.unicodeScalars.filter(isVisible))
            }
        }
        var kept = ""
        var length = 0
        for character in String(visible).trimmingCharacters(in: .whitespaces) {
            length += character.unicodeScalars.count
            guard length <= inboxSetupWordsLimit else { break }
            kept.append(character)
        }
        return kept.trimmingCharacters(in: .whitespaces)
    }

    /// Emoji and some scripts need the two joiners and the two variation
    /// selectors; every other scalar that draws nothing goes, the direction
    /// marks and the tag characters among them.
    private static func isVisible(_ scalar: Unicode.Scalar) -> Bool {
        if ["\u{200C}", "\u{200D}", "\u{FE0E}", "\u{FE0F}"].contains(scalar) { return true }
        if scalar.properties.isDefaultIgnorableCodePoint { return false }
        switch scalar.properties.generalCategory {
        case .control, .format, .privateUse, .unassigned, .surrogate: return false
        default: return true
        }
    }
}
