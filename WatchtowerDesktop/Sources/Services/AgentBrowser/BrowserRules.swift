import Foundation
import os
import WebKit

/// The content rules of a grant: WebKit refuses every load of the page, its
/// frames and its workers to an address that is neither public nor granted, before
/// it connects.
@MainActor
enum BrowserRules {
    /// The rules as JSON: block all, then let back in the public sites, as
    /// `BrowserAddress.isPublic` has them, and each domain with its subdomains on the
    /// default ports. Nil when a domain is not in the spelling Go stores, which no
    /// rule could match.
    ///
    /// They match the address that is loaded (`url-filter`). `if-domain` would not
    /// do: it matches the page in the main frame, so on a granted page it would let
    /// in every host. The last rule that matches decides. WebKit gives them an address
    /// in lower case, an IP address of any spelling as four numbers or in brackets,
    /// and no port when it is the scheme's own.
    static func json(_ domains: [String], blockMedia: Bool) -> String? {
        // The sign-in part of an address ends at the last "@" before the path.
        let signin = "([^/?#@]*@)?"
        var rules = [rule(".*", "block")]
        // Two labels or more, the last with a letter first; no port.
        for scheme in ["https?", "wss?"] {
            rules.append(rule("^\(scheme)://\(signin)" + #"([^/?#@:]+\.)+[a-z][^/?#@:.]*\.?/"#, "ignore-previous-rules"))
        }
        for name in BrowserAddress.closedNames {
            rules.append(rule("^[a-z]+://\(signin)" + #"([^/?#@:]+\.)?"# + escaped(name) + #"\.?/"#, "block"))
        }
        for domain in domains {
            guard BrowserDomain.key(domain) == domain else { return nil }
            let host = signin + #"([^/?#@:]+\.)?"# + escaped(domain) + #"\.?/"#
            rules.append(rule("^https?://" + host, "ignore-previous-rules"))
            rules.append(rule("^wss?://" + host, "ignore-previous-rules"))
        }
        // What is in the page already and contacts nobody.
        for scheme in ["data", "blob", "about"] { rules.append(rule("^\(scheme):", "ignore-previous-rules")) }
        if blockMedia { rules.append(rule(".*", "block", types: ["media"])) }
        return (try? JSONSerialization.data(withJSONObject: rules)).flatMap { String(data: $0, encoding: .utf8) }
    }

    /// The segments of a video playlist may name any host. On macOS 27 WebKit
    /// checks each against the rules (`testMediaPlaylistOutsideBlocked`); that an
    /// older one does is not known, so there media does not load at all.
    static var mediaIsChecked: Bool {
        if #available(macOS 27, *) { return true }
        return false
    }

    /// Compiled under `identifier` and taken out of WebKit's store on disk at
    /// once (the result stays usable): nothing is left there after a quit.
    static func compile(_ identifier: String, _ domains: [String]) async throws -> WKContentRuleList {
        guard let json = json(domains, blockMedia: !mediaIsChecked), let store = WKContentRuleListStore.default() else {
            throw BrowserWire.Failure(.failed, "the rules of the grant cannot be made")
        }
        await cleaned.value
        do {
            guard let list = try await store.compileContentRuleList(forIdentifier: identifier, encodedContentRuleList: json) else {
                throw BrowserWire.Failure(.failed, "the rules of the grant cannot be compiled")
            }
            await remove(identifier, from: store)
            return list
        } catch let failure as BrowserWire.Failure {
            throw failure
        } catch {
            throw BrowserWire.Failure(.failed, "the rules of the grant cannot be compiled")
        }
    }

    /// Lists a crash between compiling and removing left behind; once a run.
    private static let cleaned = Task { @MainActor in await clean() }

    static func clean() async {
        guard let store = WKContentRuleListStore.default() else { return }
        for identifier in await store.availableIdentifiers() ?? [] where identifier.hasPrefix("grant-") {
            await remove(identifier, from: store)
        }
    }

    /// A list that stays on disk is a leftover, not a hole: the next start
    /// removes it.
    private static func remove(_ identifier: String, from store: WKContentRuleListStore) async {
        do {
            try await store.removeContentRuleList(forIdentifier: identifier)
        } catch {
            BrowserSocketServer.log.error("agent browser: a compiled rule list stays on disk: \((error as NSError).code)")
        }
    }

    private static func escaped(_ name: String) -> String { name.replacingOccurrences(of: ".", with: #"\."#) }

    private static func rule(_ filter: String, _ action: String, types: [String]? = nil) -> [String: Any] {
        var trigger: [String: Any] = ["url-filter": filter]
        if let types { trigger["resource-type"] = types }
        return ["trigger": trigger, "action": ["type": action]]
    }
}
