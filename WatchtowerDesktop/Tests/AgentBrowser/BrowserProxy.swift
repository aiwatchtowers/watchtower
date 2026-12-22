import CryptoKit
import Foundation
import Network
import WebKit

/// The whole network of a test browser: an HTTP proxy on the loopback that
/// answers for every host itself and writes down each request and each
/// connection that was asked for. WebKit resolves and contacts nothing else.
final class BrowserProxy: @unchecked Sendable {
    struct Reply {
        var status = 200
        var type = "text/html; charset=utf-8"
        var headers: [String: String] = [:]
        var body = ""
        /// The answer waits for `release`.
        var held = false

        static func html(_ body: String) -> Self { Self(body: "<!doctype html>" + body) }
        static func redirect(_ url: String) -> Self { Self(status: 302, headers: ["Location": url]) }
    }

    /// One WebSocket, from its answer on. The numbers start at 1 and none comes twice, so
    /// that one left over from an earlier step is not taken for the next one.
    struct Socket {
        let number: Int
        let url: String
        /// The other end of the connection on this Mac.
        let port: UInt16?
        let since = ContinuousClock.now
        /// When something last came from the other side.
        var read: ContinuousClock.Instant?
        /// When the proxy saw the other side go, and how.
        var end: (at: ContinuousClock.Instant, how: String)?
    }

    private let listener: NWListener
    private let queue = DispatchQueue(label: "browser-proxy")
    private var replies: [String: Reply] = [:]
    private var sockets: Set<String> = []
    private var opened: [Socket] = []
    private var entries: [String] = []
    /// Signalled at each new entry, for a test that holds the main thread.
    private let hasEntry = DispatchSemaphore(value: 0)
    private var waiting: [() -> Void] = []
    private var open: [NWConnection] = []

    init() throws { listener = try NWListener(using: .tcp, on: .any) }

    func start() async {
        await withCheckedContinuation { (started: CheckedContinuation<Void, Never>) in
            listener.stateUpdateHandler = { if case .ready = $0 { started.resume() } }
            listener.newConnectionHandler = { [weak self] connection in
                guard let self else { return connection.cancel() }
                open.append(connection)
                connection.start(queue: queue)
                read(connection, Data())
            }
            listener.start(queue: queue)
        }
    }

    func stop() {
        queue.sync {
            listener.cancel()
            open.forEach { $0.cancel() }
            (open, waiting) = ([], [])
        }
    }

    /// Where it listens on this Mac. WebKit sends a request for this Mac past the proxy;
    /// one for this port arrives here all the same and is written down.
    var port: UInt16? { listener.port?.rawValue }

    /// A store kept in memory whose every connection goes through this proxy.
    @MainActor
    func dataStore() -> WKWebsiteDataStore {
        let store = WKWebsiteDataStore.nonPersistent()
        if let port = listener.port {
            store.proxyConfigurations = [ProxyConfiguration(httpCONNECTProxy: .hostPort(host: "127.0.0.1", port: port))]
        }
        return store
    }

    /// Addresses that take a WebSocket.
    func serveSocket(_ url: String) { queue.sync { _ = sockets.insert(url) } }

    /// Every socket there was, the oldest first; the ones open now.
    var allSockets: [Socket] { queue.sync { opened } }

    var openSockets: [String] { allSockets.filter { $0.end == nil }.map { "#\($0.number) \($0.url)" } }

    /// `url` without the scheme, `allowed.example.com/page`; the rest get an empty page.
    func serve(_ url: String, _ reply: Reply) { queue.sync { replies[url] = reply } }

    /// Every request, `GET allowed.example.com/page`, and every tunnel,
    /// `CONNECT allowed.example.com:80`.
    var log: [String] { queue.sync { entries } }

    var requests: [String] { log.filter { !$0.hasPrefix("CONNECT ") } }

    /// Holds the calling thread until `request` was asked for once more than `seen` times:
    /// what the app is told of the page meanwhile waits. False when it never comes.
    func block(until request: String, seen: Int = 0) -> Bool {
        let end = DispatchTime.now() + .seconds(10)
        while log.filter({ $0 == request }).count <= seen {
            guard hasEntry.wait(timeout: end) == .success else { return false }
        }
        return true
    }

    func contacted(_ host: String) -> Bool { log.contains { $0.contains(host) } }

    func release() {
        queue.sync {
            waiting.forEach { $0() }
            waiting = []
        }
    }

    private func read(_ connection: NWConnection, _ buffer: Data) {
        if let end = buffer.range(of: Data("\r\n\r\n".utf8)) {
            answer(String(bytes: buffer[..<end.lowerBound], encoding: .utf8) ?? "", on: connection, rest: Data(buffer[end.upperBound...]))
            return
        }
        connection.receive(minimumIncompleteLength: 1, maximumLength: 65_536) { [weak self] data, _, isComplete, error in
            if let data, !data.isEmpty {
                self?.read(connection, buffer + data)
            } else if isComplete || error != nil {
                connection.cancel()
            }
        }
    }

    private func note(_ entry: String) {
        entries.append(entry)
        hasEntry.signal()
    }

    private func answer(_ head: String, on connection: NWConnection, rest: Data) {
        let lines = head.components(separatedBy: "\r\n")
        let words = lines[0].split(separator: " ").map(String.init)
        guard words.count > 1 else { return connection.cancel() }
        if words[0] == "CONNECT" {
            note("CONNECT \(words[1])")
            connection.send(content: Data("HTTP/1.1 200 OK\r\n\r\n".utf8), completion: .contentProcessed { [weak self] _ in
                self?.read(connection, rest)
            })
            return
        }
        let host = lines.first { $0.lowercased().hasPrefix("host:") }?.dropFirst(5).trimmingCharacters(in: .whitespaces) ?? ""
        note("\(words[0]) \(host)\(words[1])")
        if let key = lines.first(where: { $0.lowercased().hasPrefix("sec-websocket-key:") }), sockets.contains(host + words[1]) {
            return openSocket(host + words[1], key.dropFirst(18).trimmingCharacters(in: .whitespaces), on: connection)
        }
        let reply = replies[host + words[1]] ?? .html("")
        var text = "HTTP/1.1 \(reply.status) X\r\nContent-Type: \(reply.type)\r\nConnection: close\r\n"
        for (name, value) in reply.headers { text += "\(name): \(value)\r\n" }
        text += "Content-Length: \(reply.body.utf8.count)\r\n\r\n\(reply.body)"
        let send = {
            connection.send(
                content: Data(text.utf8), contentContext: .finalMessage, isComplete: true, completion: .contentProcessed { _ in }
            )
        }
        if reply.held { waiting.append(send) } else { send() }
    }

    /// Answers as a server of sockets and stays until the other side goes.
    private func openSocket(_ url: String, _ key: String, on connection: NWConnection) {
        let accept = Data(Insecure.SHA1.hash(data: Data((key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").utf8))).base64EncodedString()
        let head = "HTTP/1.1 101 X\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: \(accept)\r\n\r\n"
        var port: UInt16?
        if case .hostPort(_, let other) = connection.endpoint { port = other.rawValue }
        opened.append(Socket(number: opened.count + 1, url: url, port: port))
        connection.send(content: Data(head.utf8), completion: .contentProcessed { _ in })
        waitForEnd(of: connection, opened.count - 1)
    }

    private func waitForEnd(of connection: NWConnection, _ at: Int) {
        connection.receive(minimumIncompleteLength: 1, maximumLength: 65_536) { [weak self] data, _, isComplete, error in
            guard let self else { return connection.cancel() }
            if data?.isEmpty == false { opened[at].read = .now }
            guard isComplete || error != nil else { return waitForEnd(of: connection, at) }
            connection.cancel()
            opened[at].end = (.now, error.map { "\($0)" } ?? "closed")
        }
    }
}
