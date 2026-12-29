import Foundation
import WebKit

/// One command at work on the page: its time, and every way it can end early.
/// All its waiting goes through here, so nothing of a command that is over waits
/// on and acts later.
@MainActor
final class BrowserRun {
    let instance: BrowserInstance
    let boundary: BrowserBoundary
    private let deadline: ContinuousClock.Instant
    private let replacements: Int
    private let crashes: Int
    private let cuts: Int
    private let foreignLoads: Int
    private let duringSignin: DuringSignin
    private var script: Int?
    /// What time it is (a seam for tests, which end a command's time without waiting for it).
    let now: () -> ContinuousClock.Instant
    /// Sleeps until a time of `now`'s (a seam for tests, with `now`).
    let sleep: Sleep
    /// How long a page is still before it counts as at rest (a seam for tests).
    let quiet: Duration
    /// As a look whether the page is at rest goes to it (a seam for tests).
    let probing: () -> Void

    typealias Sleep = @MainActor (ContinuousClock.Instant) async throws -> Void
    static let realSleep: Sleep = { try await Task.sleep(until: $0, clock: .continuous) }

    /// What a command may do while a sign-in is open or a foreign page is shown: the agent
    /// never works, looks or listens where the owner's own account is open.
    enum DuringSignin {
        /// It is held back by the owner's wheel, or touches no page.
        case allowed
        /// Reading a page of the grant.
        case onGrantedPage
        case never
    }

    init(
        _ instance: BrowserInstance,
        _ boundary: BrowserBoundary,
        until deadline: ContinuousClock.Instant,
        duringSignin: DuringSignin = .allowed,
        now: @escaping () -> ContinuousClock.Instant = { .now },
        sleep: @escaping Sleep = BrowserRun.realSleep,
        quiet: Duration = BrowserSettle.quiet,
        probing: @escaping () -> Void = {}
    ) {
        self.duringSignin = duringSignin
        (self.now, self.sleep) = (now, sleep)
        (self.quiet, self.probing) = (quiet, probing)
        foreignLoads = boundary.foreignLoads
        self.instance = instance
        self.boundary = boundary
        self.deadline = deadline
        (replacements, crashes, cuts) = (boundary.replacements, instance.crashes, instance.cuts)
    }

    var left: Duration { now().duration(to: deadline) }

    /// A script of the agent's is about to run in the page. Over with the command.
    func beginScript() { script = boundary.scriptBegins() }

    /// The script begun did not parse: nothing of it ran. The page keeps the mark
    /// it had before, `ranBefore`.
    func scriptDidNotRun(ranBefore: Bool) {
        if let script { boundary.scriptDidNotRun(script, ranBefore: ranBefore) }
        script = nil
    }

    func endScript() {
        if let script { boundary.scriptEnds(script) }
        script = nil
    }

    /// Whether a page of the grant is shown, no blocked one and none of a sign-in.
    var isOnGrantedPage: Bool {
        boundary.blockedURL == nil && covers(boundary.shown)
    }

    func covers(_ url: URL?) -> Bool {
        url?.host(percentEncoded: true).map { instance.grant?.covers(host: $0) ?? false } ?? false
    }

    /// Throws when the command must not go on. A page that was replaced is not one
    /// that crashed, though WebKit calls both the end of its process.
    func check() throws {
        if let closed = instance.closed { throw closed }
        try instance.checkCut(cuts)
        try checkSignin()
        if boundary.replacements != replacements {
            // What acts may have done its work: to repeat it blindly could do it twice.
            throw BrowserWire.Failure(.failed, "the owner's page closed when the browser came back; read what is there before you go on")
        }
        if instance.crashes != crashes {
            throw BrowserWire.Failure(.crashed, "the page crashed and was loaded again; read it before you go on")
        }
        if now() >= deadline { throw Self.late }
    }

    /// For the commands that look at the page. A foreign page let through since the
    /// command began counts: nobody can tell what the result has seen.
    func checkSignin() throws {
        try instance.checkCut(cuts)
        guard duringSignin != .allowed else { return }
        if boundary.replacements != replacements {
            throw BrowserWire.Failure(.failed, "the owner's page closed when the browser came back; repeat the command")
        }
        if boundary.foreignLoads != foreignLoads || boundary.isOnForeignPage { throw Self.signingIn }
        guard instance.signin?.state == .open else { return }
        if duringSignin == .never || !isOnGrantedPage { throw Self.signingIn }
    }

    static let signingIn = BrowserWire.Failure(.ownerWheel, "the owner is signing in; try again when that is done")

    static let late = BrowserWire.Failure(.timeout, "the page did not answer in time; what the command did is not known")

    func pause(_ time: Duration) async throws {
        _ = try await wait(time) { (_: @escaping (Result<Void, Error>) -> Void) in }
        try check()
    }

    /// The first answer `start` gives, or nil after `limit`; throws at the
    /// command's own end.
    func wait<T>(_ limit: Duration? = nil, _ start: (@escaping (Result<T, Error>) -> Void) -> Void) async throws -> T? {
        try check()
        let end = min(deadline, limit.map { now() + $0 } ?? deadline)
        var timer: Task<Void, Never>?
        defer { timer?.cancel() }
        let sleep = sleep
        return try await withCheckedThrowingContinuation { continuation in
            let answer = OneAnswer<T?>(continuation)
            let late = end >= deadline
            timer = Task {
                guard (try? await sleep(end)) != nil else { return }
                answer.give(late ? .failure(Self.late) : .success(nil))
            }
            start { answer.give($0.map(Optional.some)) }
        }
    }

    /// Runs a function body in the agent's world. Nil after `limit`, or when the
    /// page went away under it. `sending` is told right before the body goes out,
    /// after the last check: a time up before then sends nothing.
    func script(
        _ body: String,
        _ arguments: [String: Any] = [:],
        in frame: WKFrameInfo? = nil,
        limit: Duration? = nil,
        sending: () -> Void = {}
    ) async throws -> Any? {
        let view = instance.webView
        do {
            let value: Any? = try await wait(limit) { done in
                sending()
                view.callAsyncJavaScript(body, arguments: arguments, in: frame, in: BrowserScripts.world) { done($0) }
            }
            try check()
            return value
        } catch let failure as BrowserWire.Failure {
            throw failure
        } catch {
            // The end of a process shows here before the delegate tells.
            if (error as? WKError)?.code == .webContentProcessTerminated { try await pause(.milliseconds(200)) }
            try check()
            throw error
        }
    }
}

/// Waits until the page has taken in what was done to it.
@MainActor
struct BrowserSettle {
    static let quiet: Duration = .milliseconds(500)
    static let cap: Duration = .seconds(10)
    /// What a command keeps of its time for its answer: one that has acted says so.
    static let margin: Duration = .seconds(1)
    /// How long after a click a page may still change its address by itself, with
    /// nothing that tells (GitHub does). By the page's own clock once it has heard
    /// the click: on a busy Mac the page may run later than the app.
    static let lateAddress: Duration = .milliseconds(2200)
    private static let step: Duration = .milliseconds(50)

    private let run: BrowserRun
    private let url: URL?
    private let loads: BrowserBoundary.Loads
    private let before: Activity?

    /// How often a document changed, and how long ago it last did.
    struct Activity {
        let document: String
        let count: Int
        let quiet: Duration
        /// Whether the page heard a click or a key; not when a frame took it.
        let isActHeard: Bool
        /// Whether `lateAddress` is up since then, by the page's clock.
        let isLateOver: Bool
    }

    /// Taken before the action; `watched` is what `activity` said then, nil when the
    /// document before does not matter.
    init(_ run: BrowserRun, watched: Activity?) {
        self.run = run
        before = watched
        url = run.instance.webView.url
        loads = run.boundary.loads
    }

    /// Nil where the agent's script is not: a page on its way out or in.
    static func activity(_ run: BrowserRun, start: Bool, limit: Duration) async throws -> Activity? {
        let value: Any?
        do {
            value = try await run.script(
                "return globalThis.__wt?.ready === true ? __wt.quiet(start, late) : null",
                ["start": start, "late": lateAddress / .milliseconds(1)], limit: min(limit, .seconds(2)),
                sending: start ? {} : run.probing
            )
        } catch let failure as BrowserWire.Failure {
            throw failure
        } catch {
            return nil
        }
        guard let now = value as? [String: Any], let document = now["id"] as? String, let count = now["count"] as? Int,
              let quiet = now["quiet"] as? Double, let quiet = Int(exactly: quiet.rounded()) else { return nil }
        let isLateOver = now["isLateOver"] as? Bool
        return Activity(document: document, count: count, quiet: .milliseconds(quiet),
                        isActHeard: isLateOver != nil, isLateOver: isLateOver == true)
    }

    /// A window the page asked for since, to a host that may not open.
    var refusedWindow: URL? {
        run.boundary.loads.refusedWindows == loads.refusedWindows ? nil : run.boundary.loads.refusedWindow
    }

    /// After an address was asked for, in the call `id` of `load`: until it is there.
    /// Throws what kept it from coming, or at the command's end. A page that came in
    /// its place is a failure, whoever opened it: the agent must not take it for its own.
    func loaded(_ id: Int) async throws {
        var idle = 0
        waiting: while true {
            try run.check()
            let now = run.boundary.loads
            // A blocked page from before stays until the new one is there.
            if now.blocked != loads.blocked { return }
            guard now.asked.id == id else { throw Self.replaced }
            switch now.asked.fate {
            case .shown: break waiting
            case .failed(let error): throw Self.failure(error)
            case .lost: throw Self.replaced
            case .coming: break
            }
            idle = run.instance.webView.isLoading || run.boundary.isComing ? 0 : idle + 1
            if idle > 2, run.boundary.isMove { break }
            if idle > 20 { throw Self.noPage }
            try await run.pause(Self.step)
        }
        _ = try await rest(mayMove: false)
        guard run.boundary.loads.asked.id == id else { throw Self.replaced }
    }

    private static let replaced = BrowserWire.Failure(
        .failed, "another page took the place of the one asked for; read what is there, or open the address again"
    )
    private static let noPage = BrowserWire.Failure(.failed, "the address gave no page to show; the browser saves no files")

    private static func failure(_ error: Error) -> BrowserWire.Failure {
        let code = error as NSError
        if code.domain == "WebKitErrorDomain" { return noPage }
        return .init(.failed, "the page did not load: \(error.localizedDescription)")
    }

    /// After an action: until a page it led to is there, or the address changed,
    /// and nothing moves for a while; `cap` at most, and never up to the command's
    /// own end. Whether anything changed.
    func rest(mayMove: Bool) async throws -> Bool {
        let start = run.now()
        let end = start + min(Self.cap, run.left - Self.margin)
        var last = before
        var isSeen = false
        while run.now() < end {
            try await run.pause(Self.step)
            if run.boundary.blockedURL != nil { break }
            isSeen = false
            // A page let through that WebKit has yet to start is on its way, though nothing shows it.
            if run.instance.webView.isLoading || run.boundary.isStarting { continue }
            // A sign-in page is not the agent's to look at.
            if !run.isOnGrantedPage { break }
            let hasMoved = hasMoved, begun = run.boundary.loads.begun
            guard let seen = try await Self.activity(run, start: false, limit: run.now().duration(to: end)) else { continue }
            // The page's timers that were due ran before the answer, and WebKit asked about
            // where they lead before it came: such a page is not at rest.
            if run.boundary.loads.begun != begun || run.instance.webView.isLoading || run.boundary.isStarting { continue }
            (last, isSeen) = (seen, true)
            let isLateOver = seen.isActHeard ? seen.isLateOver : start.duration(to: run.now()) >= Self.lateAddress
            let mayStillMove = mayMove && !hasMoved && !isLateOver
            if seen.quiet >= run.quiet, !mayStillMove { break }
        }
        // A page that never ends loading may have changed all the same.
        if !isSeen, run.isOnGrantedPage, run.left > .zero {
            last = try await Self.activity(run, start: false, limit: run.left / 2) ?? last
        }
        return hasMoved || last?.document != before?.document || last?.count != before?.count
    }

    private var hasMoved: Bool { run.boundary.loads.committed != loads.committed || run.instance.webView.url != url }
}
