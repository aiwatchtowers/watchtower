import Darwin
import Foundation

package protocol StreamDeckKeyListening: AnyObject, Sendable {
    /// `answer` is the whole line with its newline. `onRefusal` is called on the listener's queue.
    func start(answer: Data, onRefusal: @escaping @Sendable (StreamDeckPeerRefusal) -> Void) throws
    /// Closes the listener and removes the socket file. Safe to call twice.
    func stop()
}

/// The unix socket the Stream Deck plugin reads its signing key from. A peer that passes `check` gets one line
/// and the end; a refused one gets the end alone, and the plugin takes that for a refusal. So a full listener
/// closes nothing: the next connection waits in the listen queue. Nothing is read from a peer. A connection
/// whose check is still running when its listener stops gets no key. A peer that left during its check, so that
/// it could not be read, is not a refused program: nothing is logged or told.
package final class StreamDeckKeySocket: StreamDeckKeyListening, @unchecked Sendable {
    package static let defaultPath: String = {
        let base = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
            ?? FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library/Application Support")
        return base.appendingPathComponent("Watchtower/deck.sock").path
    }()

    private static let maxConnections = 4

    /// A running listener and the socket file it made.
    private struct Running {
        let source: any DispatchSourceRead
        let file: FileIdentity
    }

    private struct FileIdentity: Equatable {
        let device: dev_t
        let inode: ino_t

        init?(path: String) {
            var info = stat()
            guard lstat(path, &info) == 0 else { return nil }
            device = info.st_dev
            inode = info.st_ino
        }
    }

    private let path: String
    private let check: @Sendable (Int32) -> StreamDeckPeerRefusal?
    private let log: @Sendable (String) -> Void
    private let connectionQueue = DispatchQueue(label: "stream-deck-key.connection", attributes: .concurrent)
    private let lock = NSLock()
    private var running: Running?

    package init(
        path: String,
        check: @escaping @Sendable (Int32) -> StreamDeckPeerRefusal?,
        log: @escaping @Sendable (String) -> Void
    ) {
        self.path = path
        self.check = check
        self.log = log
    }

    deinit { stop() }

    package func start(answer: Data, onRefusal: @escaping @Sendable (StreamDeckPeerRefusal) -> Void) throws {
        lock.lock()
        defer { lock.unlock() }
        stopLocked()
        let (fd, file) = try bindSocket()
        // A queue of its own for each start: it is blocked while the listener is full, and the listener that
        // replaces it must not wait for that.
        let source = DispatchSource.makeReadSource(
            fileDescriptor: fd, queue: DispatchQueue(label: "stream-deck-key.accept")
        )
        let slots = DispatchSemaphore(value: Self.maxConnections)
        source.setEventHandler { [weak source, connectionQueue, check, log] in
            // One connection for each event: the source fires again while more of them wait.
            slots.wait()
            guard let source, !source.isCancelled, let conn = Self.acceptPeer(fd) else {
                slots.signal()
                return
            }
            connectionQueue.async {
                let refusal = check(conn)
                // Stopped or replaced during the check: the answer is retired, and nobody waits for a refusal.
                let retired = source.isCancelled
                let sent = !retired && refusal == nil && Self.send(answer, to: conn)
                let left = refusal == .unreadable && Self.hasLeft(conn)
                close(conn)
                slots.signal()
                guard !retired, !left else { return }
                if let refusal {
                    log("Stream Deck: key not given: \(refusal.rawValue)")
                    onRefusal(refusal)
                } else if !sent {
                    log("Stream Deck: the key was not delivered")
                }
            }
        }
        source.setCancelHandler { close(fd) }
        running = Running(source: source, file: file)
        source.resume()
    }

    package func stop() {
        lock.lock()
        defer { lock.unlock() }
        stopLocked()
    }

    private func stopLocked() {
        guard let running else { return }
        self.running = nil
        running.source.cancel()
        // A second copy of the app may have taken the path: its file stays.
        if FileIdentity(path: path) == running.file { unlink(path) }
    }

    /// A listening socket at `path`, only the owner's to open, in place of whatever file was there. Makes the
    /// path's folder when there is none.
    private func bindSocket() throws -> (fd: Int32, file: FileIdentity) {
        guard path.utf8.count < MemoryLayout.size(ofValue: sockaddr_un().sun_path) else {
            throw UnixSocket.Failure.pathTooLong
        }
        // On a new Mac nothing may have made the app's folder yet; one that is there keeps its mode. When it
        // cannot be made, the bind below says why.
        try? FileManager.default.createDirectory(
            atPath: (path as NSString).deletingLastPathComponent, withIntermediateDirectories: true,
            attributes: [.posixPermissions: 0o700]
        )
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { throw UnixSocket.Failure.io(errno) }
        guard fcntl(fd, F_SETFD, FD_CLOEXEC) == 0, fcntl(fd, F_SETFL, O_NONBLOCK) == 0,
              unlink(path) == 0 || errno == ENOENT else { throw Self.failure(closing: fd) }
        var addr = OwnerConfirmIO.address(path)
        let bound = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                bind(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard bound == 0, let file = FileIdentity(path: path) else { throw Self.failure(closing: fd) }
        // Nobody can connect before `listen`, so the file is never open to others.
        guard chmod(path, 0o600) == 0, listen(fd, 16) == 0 else {
            let failure = Self.failure(closing: fd)
            unlink(path)
            throw failure
        }
        return (fd, file)
    }

    private static func failure(closing fd: Int32) -> UnixSocket.Failure {
        let err = errno
        close(fd)
        return .io(err)
    }

    /// The next waiting connection, nil when there is none. The options are refused for a peer that already
    /// left; it is closed here, so it is neither written to (a SIGPIPE) nor taken for a refused program.
    private static func acceptPeer(_ fd: Int32) -> Int32? {
        let conn = accept(fd, nil, nil)
        guard conn >= 0 else { return nil }
        var on: Int32 = 1
        var limit = timeval(tv_sec: 1, tv_usec: 0)
        // An accepted socket inherits O_NONBLOCK; its write blocks, for as long as the send limit.
        guard fcntl(conn, F_SETFD, FD_CLOEXEC) == 0, fcntl(conn, F_SETFL, 0) == 0,
              setsockopt(conn, SOL_SOCKET, SO_NOSIGPIPE, &on, socklen_t(MemoryLayout<Int32>.size)) == 0,
              setsockopt(conn, SOL_SOCKET, SO_SNDTIMEO, &limit, socklen_t(MemoryLayout<timeval>.size)) == 0 else {
            close(conn)
            return nil
        }
        return conn
    }

    /// Whether the peer closed its end. Asked with `POLLOUT`: with `POLLIN` a peer that ended only its own side
    /// and still reads would look the same.
    private static func hasLeft(_ conn: Int32) -> Bool {
        var end = pollfd(fd: conn, events: Int16(POLLOUT), revents: 0)
        return poll(&end, 1, 0) == 1 && end.revents & Int16(POLLHUP) != 0
    }

    /// False when the peer left, or did not take the whole line within the send limit.
    private static func send(_ answer: Data, to conn: Int32) -> Bool {
        answer.withUnsafeBytes { raw in
            var sent = write(conn, raw.baseAddress, raw.count)
            while sent < 0, errno == EINTR { sent = write(conn, raw.baseAddress, raw.count) }
            return sent == raw.count
        }
    }
}
