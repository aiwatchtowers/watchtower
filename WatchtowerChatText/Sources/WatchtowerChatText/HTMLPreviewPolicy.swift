import Foundation

/// The rules of the sandboxed in-app HTML view (html chat artifacts and the
/// workbench html preview, board #535). HTML there may come from synced data
/// through a prompt injection, so the page gets JavaScript but no bridge to
/// the app and no way to leave its own content. A chat artifact gets no
/// network at all; a workbench file preview gets its folder's visible files
/// through the `scheme` handler and only scripts, style sheets, fonts and
/// images from the CDN allowlist (`cdnHosts`, #563) — never fetch/XHR,
/// sockets, media, documents or any other host.
public enum HTMLPreviewPolicy {
    /// The only hosts a workbench html file may load from, in the app and in
    /// the browser (#563): the common CDNs a deck uses, and Google Fonts.
    /// Everything else external is blocked and named in a banner
    /// (`HTMLBlockedResources`); nothing is fetched on the page's behalf.
    public static let cdnHosts = [
        "cdn.jsdelivr.net", "cdnjs.cloudflare.com", "unpkg.com", "fonts.googleapis.com", "fonts.gstatic.com"
    ]

    /// What a workbench file preview may load from a CDN.
    public static let cdnResourceTypes = ["script", "style-sheet", "font", "image"]

    /// The URL scheme a workbench file preview is served under in the app
    /// (#563): `wtpreview://<token>/<path below the folder>`, the token one
    /// load's own (a late request of an earlier page is never answered from
    /// a later folder). Its handler serves only what `previewFile` resolves —
    /// the folder's own files, no hidden one, none through a symlink out or
    /// into a hidden one — the same rules the browser's loopback server
    /// applies, under `contentSecurityPolicy`.
    public static let scheme = "wtpreview"

    /// What the preview's own files may be loaded as: never fetch/XHR, so a
    /// page's script cannot read its siblings as text (the CSP says the same).
    public static let fileResourceTypes = ["document", "image", "style-sheet", "script", "font", "media", "svg-document"]

    /// Runs before any page script, in every frame of every sandboxed page (the Mac's and the phone's): no peer
    /// connections, which are not content-blocked loads.
    public static let removeWebRTC = """
    (() => { for (const name of ["RTCPeerConnection", "webkitRTCPeerConnection", "RTCDataChannel"]) {
      try { Object.defineProperty(window, name, { value: undefined, writable: false, configurable: false }); } catch (e) {}
    } })();
    """

    /// WebKit content rules: block every load, then let back in only what
    /// stays on the machine — `about:`/`data:`/`blob:` always. A chat
    /// artifact gets nothing else: no network of any scheme. A workbench file
    /// preview also gets its own `scheme` (whose handler refuses hidden files)
    /// for `fileResourceTypes` and https subresources of type script, style sheet, font and image
    /// from the `cdnHosts` only. Fetch/XHR, WebSocket, media, raw loads,
    /// documents over the network and every other host stay blocked, and
    /// http/ws and `file:` never load. (Content-rule regexes have no `|`,
    /// hence one rule per scheme and per host.)
    public static func contentRules(allowFiles: Bool) -> String {
        var rules = [#"{"trigger":{"url-filter":".*"},"action":{"type":"block"}}"#]
        rules += ["^about:", "^data:", "^blob:"].map { allow($0, types: nil) }
        if allowFiles {
            rules.append(allow("^\(scheme):", types: fileResourceTypes))
            rules += cdnHosts.map { allow(jsonEscaped("^https://" + regexEscaped($0) + "/"), types: cdnResourceTypes) }
        }
        return "[" + rules.joined(separator: ",") + "]"
    }

    private static func allow(_ filter: String, types: [String]?) -> String {
        let typeList = types.map { #","resource-type":["# + $0.map { "\"\($0)\"" }.joined(separator: ",") + "]" } ?? ""
        return #"{"trigger":{"url-filter":"\#(filter)"\#(typeList)},"action":{"type":"ignore-previous-rules"}}"#
    }

    /// The preview URL of `file` (under `folder`) for the load `token`
    /// (lowercase letters and digits): each path component below the folder
    /// percent-encoded, `%` included. Nil when `file` is not under `folder`.
    public static func pageURL(file: URL, folder: URL, token: String) -> URL? {
        let base = folder.standardizedFileURL.path
        let prefix = base.hasSuffix("/") ? base : base + "/"
        let path = file.standardizedFileURL.path
        guard path.hasPrefix(prefix) else { return nil }
        let allowed = CharacterSet.urlPathAllowed.subtracting(["/", "?", "#", "%", ";"])
        let segments = path.dropFirst(prefix.count).split(separator: "/").map {
            String($0).addingPercentEncoding(withAllowedCharacters: allowed) ?? ""
        }
        guard !segments.isEmpty, !segments.contains("") else { return nil }
        return URL(string: "\(scheme)://\(token)/" + segments.joined(separator: "/"))
    }

    public enum ByteRange: Equatable, Sendable {
        /// No header, or one this server ignores (malformed, several ranges):
        /// the whole body.
        case whole
        case partial(Range<Int>)
        /// Starts at or past the end: 416.
        case unsatisfiable
    }

    /// The byte range a `Range: bytes=a-b` header asks of a body of
    /// `length` bytes (media seek), clamped to it.
    public static func byteRange(_ header: String?, length: Int) -> ByteRange {
        guard let header, header.lowercased().hasPrefix("bytes=") else { return .whole }
        let spec = header.dropFirst("bytes=".count).trimmingCharacters(in: .whitespaces)
        guard !spec.contains(","), let dash = spec.firstIndex(of: "-") else { return .whole }
        let first = spec[..<dash], last = spec[spec.index(after: dash)...]
        if first.isEmpty {
            guard let suffix = Int(last) else { return .whole }
            return suffix > 0 && length > 0 ? .partial(max(0, length - suffix)..<length) : .unsatisfiable
        }
        guard let start = Int(first) else { return .whole }
        guard start < length else { return .unsatisfiable }
        if last.isEmpty { return .partial(start..<length) }
        guard let end = Int(last), end >= start else { return .whole }
        return .partial(start..<min(end + 1, length))
    }

    /// Whether the view may navigate to `url`. An in-memory page (`page`
    /// nil) stays on `about:` documents (it is `about:blank`, an iframe's
    /// `srcdoc` is `about:srcdoc`). A file preview stays on its own `page`
    /// (any fragment), and a frame inside it may show another file of the
    /// same load (scheme and token) with no hidden (dot) segment (#563; the
    /// handler resolves symlinks). Every other navigation — a clicked link,
    /// `location = …`, a form — is cancelled; a link the owner clicked may
    /// then open in the browser (`recordOwnerClicks`, `browserLink`).
    public static func allowsNavigation(to url: URL?, isMainFrame: Bool, page: URL?) -> Bool {
        guard let url, let urlScheme = url.scheme?.lowercased() else { return false }
        if urlScheme == "about" { return true }
        guard let page, urlScheme == scheme, let token = page.host?.lowercased(),
              url.host?.lowercased() == token else { return false }
        if withoutFragment(url) == withoutFragment(page) { return true }
        guard !isMainFrame, let path = URLComponents(url: url, resolvingAgainstBaseURL: false)?.percentEncodedPath else {
            return false
        }
        return !path.split(separator: "/").contains { ($0.removingPercentEncoding ?? ".").hasPrefix(".") }
    }

    /// Run in an isolated content world of every frame at document start
    /// (#1203): remembers the link of the owner's own single mouse click —
    /// a trusted `click` (`isTrusted`, which no script can forge) with
    /// `detail` 1 and the main button — as its absolute URL and time. A
    /// script's click, a keyboard activation (`detail` 0) and the second
    /// click of a double-click record nothing and clear what was there. It
    /// prevents nothing: a cancelled navigation is the view's job, and
    /// WebKit's link preconnect is off in the view's preferences. The
    /// page's scripts cannot see this world, and it uses only its own
    /// prototypes, so a page cannot clobber what it reads (the record is set
    /// at document start, so a page element named like it is never read).
    public static let recordOwnerClicks = """
    (() => {
      window.watchtowerOwnerClick = null;
      const selector = "a[href], area[href], a[*|href]";
      const matches = Element.prototype.matches, getAttribute = Element.prototype.getAttribute;
      const getAttributeNS = Element.prototype.getAttributeNS;
      const baseURI = Object.getOwnPropertyDescriptor(Node.prototype, "baseURI").get;
      const path = Event.prototype.composedPath, now = Date.now;
      window.addEventListener("click", (event) => {
        window.watchtowerOwnerClick = null;
        if (!event.isTrusted || event.detail !== 1 || event.button !== 0) return;
        for (const node of path.call(event)) {
          if (!(node instanceof Element) || !matches.call(node, selector)) continue;
          const raw = getAttribute.call(node, "href") ?? getAttributeNS.call(node, "http://www.w3.org/1999/xlink", "href");
          try { window.watchtowerOwnerClick = { href: new URL(raw ?? "", baseURI.call(node)).href, at: now() }; } catch (e) {}
          return;
        }
      }, true);
    })();
    """

    /// How long after the owner's click its link may still be taken.
    public static let ownerClickWindowMs = 1000

    /// A `callAsyncJavaScript` body for `recordOwnerClicks`' world in the
    /// frame a link navigation came from: the URL of the owner's last click
    /// if it is at most `ownerClickWindowMs` old, else null. Taken once.
    public static let takeOwnerClick = """
    const click = window.watchtowerOwnerClick;
    window.watchtowerOwnerClick = null;
    return (click && Date.now() - click.at <= \(ownerClickWindowMs)) ? click.href : null;
    """

    /// The link the owner clicked, if it may open in the default browser
    /// (#1203, CHAT-05 amendment, ask #1093): `http` or `https` with a host.
    /// Anything else (`file:`, `mailto:`, `javascript:`, `data:`, the
    /// preview's own scheme) opens nothing.
    public static func browserLink(_ raw: String?) -> URL? {
        guard let raw, let url = URL(string: raw), let urlScheme = url.scheme?.lowercased(),
              urlScheme == "http" || urlScheme == "https", let host = url.host, !host.isEmpty else { return nil }
        return url
    }

    /// Html and htm files get a Preview in the code viewer.
    public static func isHTMLFile(_ path: String) -> Bool {
        let ext = (path as NSString).pathExtension.lowercased()
        return ext == "html" || ext == "htm"
    }

    // MARK: helpers

    /// `text` with the regex metacharacters of a content-rule url-filter escaped.
    public static func regexEscaped(_ text: String) -> String {
        var out = ""
        for char in text {
            if #"\^$.*+?()[]{}|"#.contains(char) { out.append("\\") }
            out.append(char)
        }
        return out
    }

    private static func jsonEscaped(_ text: String) -> String {
        text.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"")
    }

    private static func withoutFragment(_ url: URL) -> String {
        var components = URLComponents(url: url, resolvingAgainstBaseURL: false)
        components?.fragment = nil
        components?.query = nil
        return components?.string ?? url.absoluteString
    }
}
