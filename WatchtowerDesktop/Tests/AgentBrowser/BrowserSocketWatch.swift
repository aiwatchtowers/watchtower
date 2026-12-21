import Darwin
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// A socket of the proxy and the page that opened it.
struct WatchedSocket {
    let number: Int
    /// The last socket before the page loaded: every later one is the page's.
    let after: Int
    /// Which pass of the test it is of.
    let pass: String
    /// The process of the page. Not public: for messages and for the test of its end.
    let process: pid_t?
}

/// A test waits for a socket that was not there before, and for the end of that one.
extension BoundaryFixture {
    /// Give it to `socketOpens`; taken before the page that opens the socket loads.
    var lastSocket: Int { proxy.allSockets.last?.number ?? 0 }

    @discardableResult
    func socketOpens(
        after last: Int, _ pass: String = "the only pass", file: StaticString = #filePath, line: UInt = #line
    ) async -> WatchedSocket {
        await eventually("a socket after #\(last) opens, \(pass)", file: file, line: line) { lastSocket > last }
        return WatchedSocket(number: last + 1, after: last, pass: pass, process: webProcess)
    }

    func giveBack() {
        steps.append(("the wheel was returned", .now))
        instance.wheel.giveBack()
    }

    func socketEnds(_ socket: WatchedSocket, file: StaticString = #filePath, line: UInt = #line) async {
        let isOver = { self.proxy.allSockets.contains { $0.number == socket.number && $0.end != nil } }
        guard await !eventually("socket #\(socket.number) is gone, \(socket.pass)", file: file, line: line, isOver) else { return }
        XCTFail(facts(socket), file: file, line: line)
    }

    /// The watched socket ends, and every other the page opened after it: a second one
    /// would otherwise go unnoticed. One left from before the page is not its own.
    func pageSocketsEnd(_ socket: WatchedSocket, file: StaticString = #filePath, line: UInt = #line) async {
        await socketEnds(socket, file: file, line: line)
        let left = { self.proxy.allSockets.filter { $0.number > socket.after && $0.end == nil } }
        let what = "every socket after #\(socket.after) is gone, \(socket.pass)"
        guard await !eventually(what, file: file, line: line, { left().isEmpty }) else { return }
        for other in left() {
            let leftover = WatchedSocket(number: other.number, after: socket.after, pass: socket.pass, process: socket.process)
            XCTFail(facts(leftover), file: file, line: line)
        }
    }

    // MARK: - Processes

    var webProcess: pid_t? { Self.process("_webProcessIdentifier", of: view) }

    static func isAlive(_ process: pid_t) -> Bool { kill(process, 0) == 0 || errno == EPERM }

    private static func process(_ key: String, of object: NSObject) -> pid_t? {
        guard object.responds(to: NSSelectorFromString(key)) else { return nil }
        return (object.value(forKey: key) as? pid_t).flatMap { $0 > 0 ? $0 : nil }
    }

    // MARK: - A socket that stays

    /// All that tells who still has the connection.
    private func facts(_ watched: WatchedSocket) -> String {
        guard let socket = proxy.allSockets.first(where: { $0.number == watched.number }) else {
            return "socket #\(watched.number) never opened; all: \(proxy.allSockets.map(\.number))"
        }
        let now = ContinuousClock.now
        func ago(_ time: ContinuousClock.Instant?) -> String {
            time.map { "\($0.duration(to: now).formatted(.units(allowed: [.seconds, .milliseconds]))) ago" } ?? "never"
        }
        func state(_ process: pid_t?) -> String { process.map { "\($0), \(Self.isAlive($0) ? "alive" : "gone")" } ?? "unknown" }
        let network = Self.process("_networkProcessIdentifier", of: view.configuration.websiteDataStore)
        return """
            socket #\(socket.number) to \(socket.url), \(watched.pass), opened \(ago(socket.since))
            \(steps.map { "\($0.what) \(ago($0.at))" }.joined(separator: "; "))
            the page's web process: \(state(watched.process)); the view's now: \(state(webProcess))
            the proxy last read from it \(ago(socket.read)), saw its end \(ago(socket.end?.at)) \(socket.end?.how ?? "")
            WebKit's network process: \(state(network))
            who has port \(socket.port.map(String.init) ?? "?"): \(Self.holders(of: socket.port))
            open: \(proxy.openSockets)
            """
    }

    private static func holders(of port: UInt16?) -> String {
        guard let port else { return "unknown" }
        let lsof = Process(), output = Pipe()
        lsof.executableURL = URL(fileURLWithPath: "/usr/sbin/lsof")
        lsof.arguments = ["-nP", "-iTCP:\(port)"]
        (lsof.standardOutput, lsof.standardError) = (output, FileHandle.nullDevice)
        do { try lsof.run() } catch { return "\(error)" }
        let text = String(bytes: output.fileHandleForReading.readDataToEndOfFile(), encoding: .utf8) ?? ""
        lsof.waitUntilExit()
        return text.isEmpty ? "nobody" : "\n" + text
    }
}
