import Foundation
import WebKit

/// Puts a page together from its documents: the main one with the frames it may
/// enter, and those of other granted origins, each read by its own script.
@MainActor
struct BrowserPageReader {
    let run: BrowserRun
    /// Reads one document; nil is the main one.
    let read: (WKFrameInfo?, Duration?) async throws -> [String: Any]?

    private static let frameLimit: Duration = .seconds(1)
    /// WebKit's private list of a view's frames (a test may name one that is not there).
    static var framesSelector = NSSelectorFromString("_frames:")

    init(run: BrowserRun, read: @escaping (WKFrameInfo?, Duration?) async throws -> [String: Any]? = { _, _ in nil }) {
        self.run = run
        self.read = read
    }

    /// Nil when the page is none the script is in.
    func text() async throws -> String? {
        guard let main = try await read(nil, nil), let parts = main["parts"] as? [Any] else { return nil }
        var frames: [(host: String, parts: [Any])] = []
        var seen: Set<String> = [main["id"] as? String ?? ""]
        for info in run.boundary.frames {
            let found: [String: Any]?
            do {
                found = try await read(info, Self.frameLimit)
            } catch let failure as BrowserWire.Failure {
                throw failure
            } catch {
                continue // The frame is gone.
            }
            guard let found, let id = found["id"] as? String, let parts = found["parts"] as? [Any], seen.insert(id).inserted else { continue }
            frames.append((found["host"] as? String ?? "", parts))
        }
        var text = join(parts, &frames)
        // Those whose address is no longer the one the page gave them.
        while !frames.isEmpty {
            let frame = frames.removeFirst()
            text += "\n\n[frame: \(frame.host)]\n" + join(frame.parts, &frames)
        }
        return text
    }

    /// Whether a document of the grant holds a frame its script does not find: one in
    /// a closed shadow root, where the world of the scripts cannot see. Never where it
    /// can (`BrowserScripts.seesClosedRoots`). WebKit's own list of frames is the
    /// measure; without it, or without an answer, a frame may be hidden.
    func hasHiddenFrame() async throws -> Bool {
        try await lookForHiddenFrame()?.isHidden ?? false
    }

    /// What a look for a hidden frame found, and WebKit's frames it looked at.
    struct HiddenLook {
        let isHidden: Bool
        /// Nil when WebKit gave none.
        let frames: [String]?
    }

    /// Nil where the world sees closed roots: there nothing is looked for.
    func lookForHiddenFrame() async throws -> HiddenLook? {
        if BrowserScripts.seesClosedRoots { return nil }
        guard let root = try await frameTree() else { return HiddenLook(isHidden: true, frames: nil) }
        return HiddenLook(isHidden: try await isHiding(root), frames: Self.frames(root))
    }

    /// WebKit's frames now, each by its origin and address, in the order of its tree:
    /// what changes when a frame comes, goes or loads another page. Nil when WebKit
    /// gives none.
    func frames() async throws -> [String]? {
        try await frameTree().flatMap(Self.frames)
    }

    private func frameTree() async throws -> NSObject? {
        let view = run.instance.webView
        let selector = Self.framesSelector
        guard view.responds(to: selector) else { return nil }
        typealias Frames = @convention(c) (AnyObject, Selector, @escaping @convention(block) (NSObject?) -> Void) -> Void
        let frames = unsafeBitCast(view.method(for: selector), to: Frames.self)
        let root: NSObject?? = try await run.wait(Self.frameLimit) { done in
            frames(view, selector) { done(.success($0)) }
        }
        return root.flatMap { $0 }
    }

    private static func frames(_ node: NSObject) -> [String]? {
        guard let info = node.value(forKey: "info") as? WKFrameInfo,
              let children = node.value(forKey: "childFrames") as? [NSObject] else { return nil }
        let origin = info.securityOrigin
        var list = ["\(origin.protocol)://\(origin.host):\(origin.port) \(info.request.url?.absoluteString ?? "")"]
        for child in children {
            guard let more = frames(child) else { return nil }
            list += more
        }
        return list
    }

    /// One node of WebKit's tree: a document of the grant whose script finds fewer frames
    /// than it has, or such a document further in. Those of other sites are not asked.
    private func isHiding(_ node: NSObject) async throws -> Bool {
        guard let info = node.value(forKey: "info") as? WKFrameInfo,
              let children = node.value(forKey: "childFrames") as? [NSObject] else { return true }
        guard let url = info.securityOrigin.address, run.boundary.isGranted(url) else { return false }
        guard !children.isEmpty else { return false }
        let found: Any?
        do {
            found = try await run.script(
                "if (globalThis.__wt?.ready !== true) return null; return __wt.frameCount()",
                in: info.isMainFrame ? nil : info, limit: Self.frameLimit
            )
        } catch let failure as BrowserWire.Failure {
            throw failure
        } catch {
            return true // Not asked: it may hide one.
        }
        guard let count = found as? Int, count >= children.count else { return true }
        for child in children {
            let hiding = try await isHiding(child)
            guard !hiding else { return true }
        }
        return false
    }

    private func join(_ parts: [Any], _ frames: inout [(host: String, parts: [Any])]) -> String {
        var texts: [String] = []
        for part in parts {
            if let text = part as? String {
                texts.append(text)
            } else if let host = (part as? [String: Any])?["host"] as? String {
                if let index = frames.firstIndex(where: { $0.host == host }) {
                    let frame = frames.remove(at: index)
                    texts.append("[frame: \(host)]\n" + join(frame.parts, &frames))
                } else {
                    texts.append("[frame: \(host)] (not read)")
                }
            }
        }
        return texts.filter { !$0.isEmpty }.joined(separator: "\n\n")
    }
}

extension WKSecurityOrigin {
    /// The origin as an address; port 0 is the scheme's own.
    var address: URL? {
        var address = URLComponents()
        (address.scheme, address.host) = (`protocol`, host)
        if port != 0 { address.port = port }
        return address.url
    }
}
