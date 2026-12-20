import ChatWire
import Foundation

/// What the agent's browser does, for the big chat's live line (spec 2026-12-19-chat-finish §9): the site it is on and
/// the action the line already shows for the running browser step. Pure: the Mac reads the panel's model into the
/// primitives of `make`; nothing here opens or creates a browser.
package struct ChatBrowserActivity: Equatable, Sendable {
    /// The host alone, never the path, the query, the port or a login.
    package let site: String
    /// The text the line shows for the step, unchanged.
    package let action: String

    package init(site: String, action: String) {
        self.site = site
        self.action = action
    }

    /// The line's text while the browser works.
    package var text: String { "\(site) · \(action)" }

    /// The activity when the site may be shown: a page is there, the agent is at the wheel (not the owner, not a sign-in,
    /// not a blocked page or a page the owner must allow), and the line's current step is a browser step (`action`).
    package static func make(address: URL?, showsPage: Bool, agentAtWheel: Bool, action: String?) -> Self? {
        guard showsPage, agentAtWheel, let action, !action.isEmpty, let site = site(of: address) else { return nil }
        return Self(site: site, action: action)
    }

    /// The host of an http(s) address, lowercased; nil for anything else.
    package static func site(of url: URL?) -> String? {
        guard let url, let scheme = url.scheme?.lowercased(), scheme == "http" || scheme == "https",
              let host = url.host(percentEncoded: false)?.lowercased(), !host.isEmpty else { return nil }
        return host
    }

    // MARK: The step

    private static let verbs: Set<String> = ["open", "read", "act", "eval", "screenshot", "login"]

    /// Whether a step is one `watchtower browser <verb>` call. Only a Bash step whose command is told for certain counts:
    /// the command comes from the step's arguments (`{"command": …}`, as the Mac's embedded chats carry them) or, with
    /// none, from its summary when that is itself such a line. A step with neither (the engine's feed names only the tool)
    /// is not told, and a compound or redirected line is not one plain call.
    package static func isBrowserStep(name: String, summary: String, argsJSON: String?) -> Bool {
        guard name == "Bash" else { return false }
        if let command = command(in: argsJSON) { return isBrowserLine(command) }
        return isBrowserLine(summary)
    }

    private static func command(in argsJSON: String?) -> String? {
        guard let data = argsJSON?.data(using: .utf8),
              let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { return nil }
        return object["command"] as? String
    }

    /// One plain line: the program (`watchtower` or a path ending in it, quoted or not), `browser`, a verb.
    static func isBrowserLine(_ line: String) -> Bool {
        let words = words(of: line)
        guard let words, words.count >= 3, words[1] == "browser", verbs.contains(words[2]) else { return false }
        let program = words[0]
        return program == "watchtower" || program.hasSuffix("/watchtower")
    }

    /// The words of a line with no shell syntax beyond single-quoted or double-quoted text; nil when the line holds a
    /// separator, a redirect, an expansion or a newline outside quotes.
    private static func words(of line: String) -> [String]? {
        var words: [String] = []
        var word = ""
        var inWord = false
        var quote: Character?
        for ch in line.trimmingCharacters(in: .whitespaces) {
            if let open = quote {
                if ch == open { quote = nil } else { word.append(ch) }
                continue
            }
            switch ch {
            case "'", "\"": quote = ch; inWord = true
            case " ", "\t":
                if inWord { words.append(word); word = ""; inWord = false }
            case "&", ";", "|", "<", ">", "`", "$", "\n", "\r", "(", ")", "\\", "{", "}", "*", "?", "~", "#", "!":
                return nil
            default: word.append(ch); inWord = true
            }
        }
        guard quote == nil else { return nil }
        if inWord { words.append(word) }
        return words
    }
}
