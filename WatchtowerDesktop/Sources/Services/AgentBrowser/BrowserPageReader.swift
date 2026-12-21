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

    init(run: BrowserRun, read: @escaping (WKFrameInfo?, Duration?) async throws -> [String: Any]?) {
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
