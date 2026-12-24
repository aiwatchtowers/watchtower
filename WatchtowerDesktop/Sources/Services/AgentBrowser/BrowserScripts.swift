import Foundation
import WebKit

/// The scripts Watchtower runs beside a page, in a content world of their own.
@MainActor
enum BrowserScripts {
    /// The page neither sees nor changes what is in it. Where WebKit offers it, it
    /// sees into closed shadow roots, where a site may keep a frame of another site
    /// (a test may set an ordinary one).
    static var world: WKContentWorld = closedRootsWorld ?? .world(name: "agent")

    /// A world that sees closed shadow roots too: on a granted page the agent reads
    /// what the owner sees on the screen, and finds every frame. Both names are
    /// private, in WebKit from macOS 15.4; nil without them, and then a count of
    /// WebKit's frames tells of a hidden one (`BrowserPageReader.hasHiddenFrame`).
    static let closedRootsWorld: WKContentWorld? = {
        let make = NSSelectorFromString("_worldWithConfiguration:")
        guard let type = NSClassFromString("_WKContentWorldConfiguration") as? NSObject.Type,
              WKContentWorld.responds(to: make) else { return nil }
        let configuration = type.init()
        let allows = NSSelectorFromString("setAllowAccessToClosedShadowRoots:")
        guard configuration.responds(to: allows), configuration.responds(to: NSSelectorFromString("setName:")) else { return nil }
        configuration.setValue(true, forKey: "allowAccessToClosedShadowRoots")
        configuration.setValue("agent", forKey: "name")
        return WKContentWorld.perform(make, with: configuration)?.takeUnretainedValue() as? WKContentWorld
    }()

    static var seesClosedRoots: Bool { closedRootsWorld.map { world === $0 } ?? false }

    /// Puts them into every document of a granted host, frames included, before
    /// the page's own run. Nil, logged, when the app's files are not there: then
    /// the commands that need them say so.
    static func agent(for domains: [String]) -> WKUserScript? {
        guard let outline = resource("BrowserOutline"), let playwright = resource("injectedScript"),
              let list = (try? JSONEncoder().encode(domains)).flatMap({ String(data: $0, encoding: .utf8) })
        else {
            BrowserSocketServer.log.error("agent browser: the scripts for reading pages are missing from the app")
            return nil
        }
        let source = """
            (() => {
            const grantedDomains = \(list);
            const makePlaywright = () => {
            const module = {};
            \(playwright)
            return new (module.exports.InjectedScript())(globalThis, {
              isUnderTest: false, sdkLanguage: 'javascript', testIdAttributeName: 'data-testid',
              stableRafCount: 1, browserName: 'webkit', customEngines: []
            });
            };
            \(outline)
            })();
            """
        return WKUserScript(source: source, injectionTime: .atDocumentStart, forMainFrameOnly: false, in: world)
    }

    static let missing = BrowserWire.Failure(.failed, "the agent browser is missing from this copy of Watchtower; install it again")

    static var areThere: Bool { resource("BrowserOutline") != nil && resource("injectedScript") != nil }

    /// The text of a script of the app's.
    static var resource: (String) -> String? = bundled
    private static var loaded: [String: String] = [:]

    static func bundled(_ name: String) -> String? {
        if let text = loaded[name] { return text }
        let bundle = AppBundle.resources
        let file = bundle.url(forResource: name, withExtension: "js")
            ?? bundle.url(forResource: name, withExtension: "js", subdirectory: "AgentBrowser")
        let text = file.flatMap { try? String(contentsOf: $0, encoding: .utf8) }
        loaded[name] = text
        return text
    }
}
