import Darwin
import Foundation
import os
import WatchtowerCore

/// The listener behind `<workspace db dir>/browser.sock` (mode 0600). One
/// server per workspace: the folder `browser` next to the socket is locked for
/// as long as it runs, so of two apps started together only one gets it, and a
/// socket file left by a crash is replaced.
///
/// Each connection has a thread that blocks in `poll`; the number of
/// connections is capped. Requests of one connection are reported in order.
final class BrowserSocketServer: @unchecked Sendable {
    enum ServerError: Error, Equatable {
        /// The path does not fit a socket address (103 bytes).
        case pathTooLong
        /// Another app serves this workspace.
        case alreadyServed
        case socket(Int32)
    }

    /// Called on the connection's thread.
    struct Events: Sendable {
        /// Checks a hello; nil lets the client in.
        var refusal: @Sendable (BrowserKey, BrowserWire.Hello) -> BrowserWire.Failure?
        var received: @Sendable (Connection, BrowserWire.Request) -> Void
        /// The client left or the server stopped. Sent for every client let in.
        var closed: @Sendable (Connection) -> Void
    }

    static let log = Logger(subsystem: Constants.bundleID, category: "agent-browser")
    static let maxConnections = 64

    private let path: String
    private let lockFolder: String
    private let helloTimeout: TimeInterval
    private let peerUID: @Sendable (Int32) -> uid_t?
    private let events: Events
    private let acceptQueue = DispatchQueue(label: "watchtower.agent-browser.accept")
    private let lock = NSLock()

    // Under `lock`.
    private var lockFD: Int32 = -1
    private var listener: Int32 = -1
    private var source: DispatchSourceRead?
    private var connections: [UUID: Connection] = [:]

    static func socketPath(databasePath: String) -> String {
        ((databasePath as NSString).deletingLastPathComponent as NSString).appendingPathComponent("browser.sock")
    }

    init(
        path: String,
        lockFolder: String,
        helloTimeout: TimeInterval = BrowserWire.helloTimeout,
        peerUID: @escaping @Sendable (Int32) -> uid_t? = BrowserSocketServer.peerUID,
        events: Events
    ) {
        self.path = path
        self.lockFolder = lockFolder
        self.helloTimeout = helloTimeout
        self.peerUID = peerUID
        self.events = events
    }

    deinit { stop() }

    static let peerUID: @Sendable (Int32) -> uid_t? = { fd in
        var uid: uid_t = 0
        var gid: gid_t = 0
        return getpeereid(fd, &uid, &gid) == 0 ? uid : nil
    }

    // MARK: - Lifecycle

    /// Takes the socket. Clients can connect from here on; they wait until
    /// `accept()`.
    func listen() throws {
        guard var address = Self.address(path) else { throw ServerError.pathTooLong }
        try lock.withLock {
            guard listener < 0 else { return }
            let held = try takeLock()
            do {
                listener = try bound(&address)
                lockFD = held
            } catch {
                close(held)
                throw error
            }
        }
    }

    func accept() {
        lock.withLock {
            guard listener >= 0, source == nil else { return }
            let fd = listener
            let source = DispatchSource.makeReadSource(fileDescriptor: fd, queue: acceptQueue)
            source.setEventHandler { [weak self] in self?.acceptWaiting(fd) }
            source.setCancelHandler { close(fd) }
            self.source = source
            source.resume()
        }
    }

    /// Ends every connection and removes the socket file. Safe to call twice.
    func stop() {
        let open: [Connection] = lock.withLock {
            guard listener >= 0 else { return [] }
            unlink(path)
            if let source {
                source.cancel()
            } else {
                close(listener)
            }
            source = nil
            listener = -1
            close(lockFD)
            lockFD = -1
            defer { connections = [:] }
            return Array(connections.values)
        }
        open.forEach { $0.shutDown() }
    }

    /// An exclusive lock on the folder; the system drops it when the process dies.
    private func takeLock() throws -> Int32 {
        do {
            try FileManager.default.createDirectory(
                atPath: lockFolder, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700]
            )
        } catch {
            Self.log.error("agent browser: no folder for the lock: \(error.localizedDescription, privacy: .public)")
            throw ServerError.socket(EACCES)
        }
        let fd = open(lockFolder, O_RDONLY | O_DIRECTORY | O_CLOEXEC)
        guard fd >= 0 else { throw ServerError.socket(errno) }
        guard flock(fd, LOCK_EX | LOCK_NB) == 0 else {
            let failure = errno
            close(fd)
            throw failure == EWOULDBLOCK ? ServerError.alreadyServed : ServerError.socket(failure)
        }
        return fd
    }

    private func bound(_ address: inout sockaddr_un) throws -> Int32 {
        // A server that does not take the lock (another program) still counts.
        if Self.answers(&address) { throw ServerError.alreadyServed }
        guard unlink(path) == 0 || errno == ENOENT else { throw ServerError.socket(errno) }
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { throw ServerError.socket(errno) }
        let size = socklen_t(MemoryLayout<sockaddr_un>.size)
        let ready = fcntl(fd, F_SETFD, FD_CLOEXEC) == 0
            && fcntl(fd, F_SETFL, O_NONBLOCK) == 0
            && Self.withSockaddr(&address) { bind(fd, $0, size) } == 0
            && chmod(path, 0o600) == 0 // before listen: nobody connects to a wider one
            && Darwin.listen(fd, 32) == 0
        guard ready else {
            let failure = errno
            close(fd)
            throw ServerError.socket(failure)
        }
        return fd
    }

    // MARK: - Connections

    private func acceptWaiting(_ listener: Int32) {
        while true {
            let fd = Darwin.accept(listener, nil, nil)
            guard fd >= 0 else {
                let failure = errno
                if failure == EINTR || failure == ECONNABORTED { continue }
                if failure != EAGAIN {
                    Self.log.error("agent browser: accept failed, errno \(failure)")
                    usleep(100_000) // out of descriptors: the source fires again at once
                }
                return
            }
            serve(fd)
        }
    }

    private func serve(_ fd: Int32) {
        var on: Int32 = 1
        _ = fcntl(fd, F_SETFD, FD_CLOEXEC)
        _ = fcntl(fd, F_SETFL, O_NONBLOCK)
        setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &on, socklen_t(MemoryLayout<Int32>.size))
        guard peerUID(fd) == getuid() else {
            Self.log.error("agent browser: a connection of another user was closed")
            close(fd)
            return
        }
        let connection = Connection(fd: fd)
        let kept = lock.withLock {
            guard self.listener >= 0, connections.count < Self.maxConnections else { return false }
            connections[connection.id] = connection
            return true
        }
        guard kept else {
            Self.log.error("agent browser: a connection was closed, too many are open")
            connection.finish()
            return
        }
        let thread = Thread { [weak self] in self?.run(connection) }
        thread.name = "watchtower.agent-browser.client"
        thread.start()
    }

    private func run(_ connection: Connection) {
        if greet(connection) {
            while let line = connection.readLine(within: nil) {
                do {
                    events.received(connection, try BrowserWire.decode(BrowserWire.Request.self, from: line))
                } catch {
                    // Without an id there is nothing to answer to.
                    Self.log.error("agent browser: a request that is not valid JSON, connection closed")
                    break
                }
            }
            connection.markGone()
            events.closed(connection)
        }
        _ = lock.withLock { connections.removeValue(forKey: connection.id) }
        connection.finish()
    }

    /// Reads and answers the hello; false when the client was not let in.
    private func greet(_ connection: Connection) -> Bool {
        guard let line = connection.readLine(within: helloTimeout) else { return false }
        let refusal: BrowserWire.Failure?
        if let hello = try? BrowserWire.decode(BrowserWire.Hello.self, from: line) {
            if hello.v != BrowserWire.version {
                refusal = .init(.badHello, "the watchtower command speaks version \(hello.v) of the browser protocol, "
                    + "the app version \(BrowserWire.version); update Watchtower and restart it")
            } else if let key = BrowserKey(wire: hello.key) {
                refusal = events.refusal(key, hello)
                connection.key = key
            } else {
                refusal = .init(.badHello, "the key is not session:<id> or chat:<id>")
            }
        } else {
            refusal = .init(.badHello, "the first line is not a hello")
        }
        connection.send(BrowserWire.HelloReply(error: refusal, ok: refusal == nil))
        return refusal == nil
    }

    // MARK: - Addresses

    private static func address(_ path: String) -> sockaddr_un? {
        var address = sockaddr_un()
        let bytes = Array(path.utf8)
        guard bytes.count < MemoryLayout.size(ofValue: address.sun_path) else { return nil }
        address.sun_family = sa_family_t(AF_UNIX)
        withUnsafeMutableBytes(of: &address.sun_path) { $0.copyBytes(from: bytes) }
        return address
    }

    private static func withSockaddr(_ address: inout sockaddr_un, _ body: (UnsafePointer<sockaddr>) -> Int32) -> Int32 {
        withUnsafePointer(to: &address) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { body($0) }
        }
    }

    private static func answers(_ address: inout sockaddr_un) -> Bool {
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { return false }
        defer { close(fd) }
        return withSockaddr(&address) { connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) } == 0
    }
}

extension BrowserSocketServer {
    /// One client. Its thread is the only reader; writes go through one serial
    /// queue, which also closes the descriptor, after the last of them.
    final class Connection: @unchecked Sendable {
        let id = UUID()
        /// Set once, before the client is let in.
        fileprivate(set) var key: BrowserKey?

        private static let writeTimeout: TimeInterval = 10
        private let fd: Int32
        private let writes = DispatchQueue(label: "watchtower.agent-browser.write")
        private let state = OSAllocatedUnfairLock(initialState: (gone: false, finished: false))
        private var buffer = Data()

        fileprivate init(fd: Int32) { self.fd = fd }

        /// Whether the client left: nothing is written to it any more.
        var isGone: Bool { state.withLock { $0.gone } }

        func send(_ value: some Encodable & Sendable) {
            do {
                var line = try BrowserWire.line(value)
                if line.count > BrowserWire.maxLine + 1, let response = value as? BrowserWire.Response {
                    let tooLong = BrowserWire.Failure(.failed, "the result does not fit one line")
                    line = try BrowserWire.line(BrowserWire.Response.failure(response.id, tooLong))
                }
                writes.async { [line] in self.write(line) }
            } catch {
                // A number JSON has no form for: the client would wait for nothing.
                BrowserSocketServer.log.error("agent browser: a reply cannot be encoded, connection closed")
                shutDown()
            }
        }

        fileprivate func markGone() { state.withLock { $0.gone = true } }

        /// Wakes the reader, which then finishes the connection.
        fileprivate func shutDown() {
            state.withLock {
                $0.gone = true
                if !$0.finished { _ = Darwin.shutdown(fd, SHUT_RDWR) }
            }
        }

        fileprivate func finish() {
            writes.async { [self] in
                state.withLock {
                    guard !$0.finished else { return }
                    $0.finished = true
                    close(fd)
                }
            }
        }

        /// The next line without its newline; nil at the end of the connection, for
        /// a line over the limit and when `seconds` pass first.
        fileprivate func readLine(within seconds: TimeInterval?) -> Data? {
            let deadline = seconds.map { DispatchTime.now() + $0 }
            var scanned = 0
            while true {
                if let end = buffer.dropFirst(scanned).firstIndex(of: UInt8(ascii: "\n")) {
                    let line = Data(buffer[..<end])
                    buffer = Data(buffer[(end + 1)...])
                    return line.count <= BrowserWire.maxLine ? line : nil
                }
                scanned = buffer.count
                guard scanned <= BrowserWire.maxLine, waitFor(POLLIN, until: deadline) else { return nil }
                var chunk = [UInt8](repeating: 0, count: 64 * 1024)
                let count = Darwin.read(fd, &chunk, chunk.count)
                if count > 0 {
                    buffer.append(contentsOf: chunk[..<count])
                } else if count == 0 || (errno != EINTR && errno != EAGAIN) {
                    return nil // a tail without its newline does not count
                }
            }
        }

        private func write(_ line: Data) {
            let deadline = DispatchTime.now() + Self.writeTimeout
            var sent = 0
            while sent < line.count, !isGone {
                let count = line.withUnsafeBytes { raw in
                    Darwin.write(fd, raw.baseAddress.map { $0 + sent }, raw.count - sent)
                }
                if count > 0 {
                    sent += count
                } else if errno == EAGAIN {
                    guard waitFor(POLLOUT, until: deadline) else { return shutDown() }
                } else if errno != EINTR {
                    return shutDown()
                }
            }
        }

        /// False once the deadline passed or the descriptor failed.
        private func waitFor(_ event: Int32, until deadline: DispatchTime?) -> Bool {
            while true {
                var wait: Int32 = -1
                if let deadline {
                    let now = DispatchTime.now()
                    guard now < deadline else { return false }
                    wait = Int32(min(60_000, (deadline.uptimeNanoseconds - now.uptimeNanoseconds) / 1_000_000 + 1))
                }
                var target = pollfd(fd: fd, events: Int16(event), revents: 0)
                let ready = poll(&target, 1, wait)
                if ready > 0 { return true }
                if ready < 0, errno != EINTR { return false }
            }
        }
    }
}
