import AppKit
import Foundation
import os
import WebKit

/// The commands that drive an agent's browser: `open`, `read`, `act`, `eval`,
/// `screenshot`, the sign-in's `login_open` and `login_state`, and `cookies`.
///
/// Each runs in the browser's queue and has a time of its own, its wait for a turn
/// included; one that runs over does nothing more. It runs only under the grant it came
/// under: the sites and logins of a newer one are not what the agent asked to use. What
/// a page says goes out as a field of a result, never as Watchtower's own words.
@MainActor
final class BrowserCommands: BrowserCommandHandler {
    /// Waits until the owner does not use the browser; false when that takes longer
    /// than the time given. Asked before `open`, `act` and `login_open` take their
    /// place in the queue, and with no time at all when their turn comes. One that
    /// waits has to answer when the browser closes.
    var mayAct: (BrowserInstance, Duration) async -> Bool = { await $0.wheel.waitForAgent(timeout: $1) }
    static let wheelWait: Duration = .seconds(60)
    /// The same for a connect run, whose MCP server ends a call before `wheelWait` is up.
    /// Must equal Go's `browserwire.ConnectWheelWait`; `waits.json` pins both.
    static let connectWheelWait: Duration = .seconds(10)

    private static func wheelWait(for key: BrowserKey) -> Duration {
        switch key {
        case .session, .chat: wheelWait
        case .connect: connectWheelWait
        }
    }

    /// Right before an event of the agent's (a seam for tests).
    var beforeInput: () -> Void = {}
    /// Right before the last check of the page that a command answers with (a seam for tests).
    var beforeAnswer: () async -> Void = {}
    /// Right before an act's last look for a hidden frame, after the element was found (a seam for tests).
    var beforeAct: () async -> Void = {}
    /// After that look, right before the frame list is compared with it (a seam for tests).
    var beforeAim: () async -> Void = {}
    /// After the frame list was compared, right before the last aim or focus (a seam for tests).
    var beforeLastAim: () async -> Void = {}
    /// Right before a press gives the element the keyboard (a seam for tests).
    var beforeFocus: () async -> Void = {}
    /// After a screenshot's first read of the frames, before the picture (a seam for tests).
    var beforeShot: () async -> Void = {}
    /// What paints a screenshot's closed frames grey (a seam for tests).
    var paint: (NSImage, [CGRect], CGSize) -> NSImage? = { BrowserScreenshotMask.paint($0, frames: $1, viewport: $2) }
    /// Each reply of a screenshot's read of the frames, as the page gave it (a seam for tests).
    var frameReply: (Any?) -> Any? = { $0 }
    /// What time it is for a command's run (a seam for tests, which end a command's time without waiting for it).
    var clock: () -> ContinuousClock.Instant = { .now }
    /// How a command's run sleeps until a time of `clock`'s (a seam for tests, with `clock`).
    var sleep: BrowserRun.Sleep = BrowserRun.realSleep
    /// How long a page is still before a command takes it as at rest (a seam for tests).
    var quiet = BrowserSettle.quiet
    /// As a look whether the page is at rest goes to it (a seam for tests).
    var probing: () -> Void = {}
    /// What time it is for the second in which keys that had come may still end (a
    /// seam for tests, which let that second pass without waiting for it).
    var keyClock: () -> ContinuousClock.Instant = { .now }
    /// After a second in vain for the end of keys that had come (a seam for tests).
    var waitedInVain: () -> Void = {}
    /// Where a sign-in starts (a seam for tests, which have no https).
    var signinAddress: (String) -> URL? = { URL(string: "https://\($0)/") }
    /// The owner is asked before a script of the agent's runs; the panel shows
    /// `instance.question` (a seam for tests, whose fixture answers Run once).
    var asked: (BrowserQuestion) -> Void = { _ in }
    /// A test's hook: the last moment before the script of an `eval` is sent to the
    /// page, once for each try.
    var beforeScript: @MainActor () async -> Void = {}
    /// How long a command may take. The CLI waits 5 s longer.
    var budget: (String) -> Duration = { $0 == BrowserWire.Command.open ? .seconds(30) : .seconds(15) }
    /// The longest answer that goes into a line (a seam for tests).
    var maxLine = BrowserWire.maxLine
    /// Keeps the app out of App Nap until the answer is called (a seam for tests).
    var stayAwake: () -> (() -> Void) = {
        let activity = ProcessInfo.processInfo.beginActivity(options: awake, reason: "a command of the agent's browser")
        return { ProcessInfo.processInfo.endActivity(activity) }
    }
    var writeFile: @Sendable (Data, _ folder: String, _ name: String, _ ext: String) throws -> String = BrowserResultFile.write

    /// macOS lets an app in the background nap: a pause of 2 ms can then take up to
    /// about 0.1 s, so a long text, which waits for the page after every key, may run
    /// out of its time.
    /// `latencyCritical` because without it the pauses stay several times too long.
    static let awake: ProcessInfo.ActivityOptions = [.userInitiatedAllowingIdleSystemSleep, .latencyCritical]

    /// The most text `type` takes. Each key waits for its own focus check (about 5.5 ms),
    /// so the command's 15 s holds about 2,700 characters: a longer text would end half typed.
    static let typeLimit = 2_000

    typealias Command = BrowserWire.Command
    typealias Failure = BrowserWire.Failure
    typealias Fields = [String: BrowserWire.JSON]

    func handle(_ req: BrowserWire.Request, on instance: BrowserInstance) async -> BrowserWire.Response {
        let script = ScriptStart()
        let cuts = instance.cuts
        do {
            guard let work = try operation(req, script) else { throw Failure(.badArgs, "unknown command \(req.cmd)") }
            guard BrowserScripts.areThere else { throw BrowserScripts.missing }
            let grantID = try grant(of: instance).id
            try checkOpen(req, on: instance)
            let duringSignin = Self.duringSignin(req.cmd)
            if let boundary = instance.boundary as? BrowserBoundary {
                // At once, not after those that wait.
                try BrowserRun(instance, boundary, until: .now, duringSignin: duringSignin).checkSignin()
            }
            // An eval asks the owner first, outside the queue; then it takes its place there.
            if req.cmd == Command.eval {
                let question = try await ask(req, on: instance, grantID: grantID)
                script.approved = { [self] run in try checkApproved(question, run) }
            }
            let turn: Turn = { [self] deadline, mayRun in
                try await instance.enqueue(until: deadline) { [self] in
                    // Only calls of this queue change the grant, so it holds to the end.
                    try checkGrant(grantID, of: instance)
                    guard await mayRun() else { return BrowserWire.Response?.none }
                    try instance.checkCut(cuts)
                    // Not before: one may wait a minute for the owner's wheel.
                    let rest = stayAwake()
                    defer { rest() }
                    return try await run(req, work, on: instance, until: deadline, duringSignin: duringSignin)
                }
            }
            if [Command.open, Command.act, Command.loginOpen].contains(req.cmd) {
                // A sign-in that is there already is only told about.
                return try await whenFree(instance, budget(req.cmd), turn) { req.cmd == Command.loginOpen && instance.signin != nil }
            }
            guard let response = try await turn(.now + budget(req.cmd), { true }) else { throw BrowserRun.late }
            return response
        } catch {
            let failure = Self.plain(error)
            // A script that never began surely did nothing.
            guard req.cmd == Command.eval, !script.hasBegun else { return .failure(req.id, failure) }
            return .failure(req.id, Failure(failure.code, failure.message, notRun: true))
        }
    }

    /// Whether the script of an `eval` was sent to the page, and what the owner's
    /// Run once holds it to.
    private final class ScriptStart {
        var hasBegun = false
        /// Throws when the page or the wheel is no longer the one the owner allowed.
        var approved: (BrowserRun) throws -> Void = { _ in }
    }

    typealias Turn = @MainActor (ContinuousClock.Instant, @escaping @MainActor () async -> Bool) async throws -> BrowserWire.Response?

    /// What acts needs the wheel twice: before it takes its place in the queue, and
    /// when its turn comes. Without it then, or with an action that came earlier still
    /// to run, it leaves the queue to others and waits again, for what is left of both
    /// its times; actions keep their order.
    ///
    /// One that `needsNoWheel` takes its turn like a command that only looks.
    private func whenFree(
        _ instance: BrowserInstance, _ budget: Duration, _ turn: Turn, needsNoWheel: @escaping @MainActor () -> Bool
    ) async throws -> BrowserWire.Response {
        let line = instance.actions
        let place = line.join()
        defer { line.leave(place) }
        let cuts = instance.cuts
        var (wheel, time) = (Self.wheelWait(for: instance.key), budget)
        while true {
            if needsNoWheel() {
                line.leave(place)
                guard let response = try await turn(.now + time, { true }) else { throw BrowserRun.late }
                return response
            }
            let asked = ContinuousClock.now
            var isFree = await mayAct(instance, max(wheel, .zero))
            if isFree { isFree = await line.waitForThoseBefore(place, until: asked + wheel) }
            if let closed = instance.closed { throw closed }
            // Not once the wheel is back: what it was to do was for the page before.
            try instance.checkCut(cuts)
            guard isFree else { throw Self.wheelRefusal(instance) }
            wheel -= asked.duration(to: .now)
            let queued = ContinuousClock.now
            line.set(place, isQueued: true)
            let response = try await turn(queued + time) { [self] in
                if needsNoWheel() { return true }
                if await mayAct(instance, .zero), line.takeTurn(place) { return true }
                line.set(place, isQueued: false)
                return false
            }
            if let response { return response }
            time -= queued.duration(to: .now)
        }
    }

    /// Why the agent may not act in `instance` now.
    static func wheelRefusal(_ instance: BrowserInstance) -> Failure {
        if instance.isSealed { return BrowserInstance.sealed }
        return instance.wheel.signinOpen
            ? Failure(.ownerWheel, "a sign-in is open in the browser; try again once the owner has ended it")
            : Failure(.ownerWheel, "the owner is using the browser, try again later")
    }

    /// A command whose turn has come.
    private func run(
        _ req: BrowserWire.Request,
        _ op: Operation,
        on instance: BrowserInstance,
        until deadline: ContinuousClock.Instant,
        duringSignin: BrowserRun.DuringSignin
    ) async throws -> BrowserWire.Response {
        // Those before this call are not its own.
        _ = instance.takeDialogs()
        guard let boundary = instance.boundary as? BrowserBoundary else { throw Failure(.failed, "the browser has no boundary") }
        let grant = try grant(of: instance)
        let run = BrowserRun(
            instance, boundary, until: deadline, duringSignin: duringSignin, now: clock, sleep: sleep, quiet: quiet, probing: probing
        )
        defer { run.endScript() }
        do {
            let answer = try await op(run, grant)
            let response = try await response(to: req, answer, grant, run)
            try run.checkSignin()
            return response
        } catch let failure as Failure where failure.code == .timeout {
            throw await afterTimeout(run, failure)
        }
    }

    private static func duringSignin(_ cmd: String) -> BrowserRun.DuringSignin {
        switch cmd {
        case Command.eval, Command.screenshot: .never
        case Command.read: .onGrantedPage
        default: .allowed
        }
    }

    private func grant(of instance: BrowserInstance) throws -> LiveGrant {
        if let closed = instance.closed { throw closed }
        guard let grant = instance.grant else {
            throw Failure(.noGrant, "the owner has not granted this browser any site; call browser_request first")
        }
        return grant
    }

    /// A grant was installed while the command waited.
    private func checkGrant(_ id: Int64, of instance: BrowserInstance) throws {
        guard try grant(of: instance).id != id else { return }
        throw Failure(.failed, "the owner's new grant set the browser up anew before this command ran, so it did nothing; run it again")
    }

    private static func plain(_ error: Error) -> Failure {
        let failure = BrowserHost.failure(error)
        return Failure(failure.code, String(failure.message.prefix(2000)), notRun: failure.notRun)
    }

    // MARK: - Answers

    enum Answer {
        /// An object, with the dialogs of the page added.
        case fields(Fields)
        /// A text of the page, whole when it has to go to a file.
        case text(String, Fields)
        /// As it is, never through a file.
        case bare(BrowserWire.JSON)
    }

    typealias Operation = @MainActor (BrowserRun, LiveGrant) async throws -> Answer

    private func operation(_ req: BrowserWire.Request, _ script: ScriptStart) throws -> Operation? {
        switch req.cmd {
        case Command.open:
            let args: OpenArguments = try arguments(req, "open takes url")
            return { try await self.open(args, $0, $1) }
        case Command.read:
            let args: ReadArguments = try arguments(req, "read takes mode (outline, aria, text, tables or links), find, offset and max_chars")
            guard args.offset ?? 0 >= 0, args.maxChars ?? 1 > 0 else {
                throw Failure(.badArgs, "offset must not be negative, and max_chars must be more than 0")
            }
            return { run, _ in try await self.read(args, run) }
        case Command.act:
            let args: ActArguments = try arguments(req, "act takes ref, action (click, type, press or select) and text")
            try args.check()
            return { run, _ in try await self.act(args, run) }
        case Command.eval:
            let args: EvalArguments = try arguments(req, "eval takes js")
            return { run, _ in try await self.eval(args.js, run, script) }
        case Command.screenshot:
            return { try await self.screenshot($0, $1) }
        case Command.loginOpen:
            let args: LoginArguments = try arguments(req, "login_open takes host and ref")
            return { try await self.loginOpen(args, $0, $1) }
        case Command.loginState:
            let args: LoginStateArguments = try arguments(req, "login_state takes clear")
            return { run, _ in try await self.loginState(args, run) }
        case Command.cookies:
            let args: CookieArguments = try arguments(req, "cookies takes host")
            return { try await self.cookies(of: args.host, req.id, $0, $1) }
        default:
            return nil
        }
    }

    private func arguments<T: Decodable>(_ req: BrowserWire.Request, _ usage: String) throws -> T {
        do { return try req.args.decoded(as: T.self) } catch { throw Failure(.badArgs, usage) }
    }

    /// The line of an answer, or that of the file it had to go into.
    private func response(
        to req: BrowserWire.Request, _ answer: Answer, _ grant: LiveGrant, _ run: BrowserRun
    ) async throws -> BrowserWire.Response {
        var fields: Fields
        var whole: String?
        switch answer {
        case let .bare(value): return .success(req.id, value)
        case let .fields(all): fields = all
        case let .text(text, all): (whole, fields) = (text, all)
        }
        let dialogs = Self.dialogs(run.instance)
        if let dialogs { fields["dialogs"] = dialogs }
        let response = BrowserWire.Response.success(req.id, .object(fields))
        if try fits(response) { return response }
        let text = try whole ?? String(bytes: BrowserWire.line(BrowserWire.JSON.object(fields)).dropLast(), encoding: .utf8) ?? ""
        let path = try await write(Data(text.utf8), "result", "txt", grant, run)
        fields = ["path": .string(path), "total_chars": .int(Int64(text.unicodeScalars.count))]
        if let dialogs { fields["dialogs"] = dialogs }
        return .success(req.id, .object(fields))
    }

    func fits(_ response: BrowserWire.Response) throws -> Bool {
        try BrowserWire.line(response).count - 1 <= maxLine
    }

    private static func dialogs(_ instance: BrowserInstance) -> BrowserWire.JSON? {
        let all = instance.takeDialogs()
        return all.isEmpty ? nil : .array(all.map { .object(["kind": .string($0.kind.rawValue), "text": .string($0.text)]) })
    }

    /// Off the main thread. The host removes the folder when the grant ends, and
    /// that wins: a file written after it finds no folder, and one written just
    /// before goes with it.
    private func write(_ data: Data, _ name: String, _ ext: String, _ grant: LiveGrant, _ run: BrowserRun) async throws -> String {
        try run.check()
        let write = writeFile
        let result = await Task.detached { Result { try write(data, grant.folder, name, ext) } }.value
        do {
            if let closed = run.instance.closed { throw closed }
            try run.checkSignin()
        } catch {
            if case let .success(path) = result { unlink(path) }
            throw error
        }
        do {
            return try result.get()
        } catch {
            BrowserSocketServer.log.error("agent browser: writing a result failed: \(error.localizedDescription)")
            throw Failure(.failed, "the result is too large for one answer and could not be saved: \(error.localizedDescription)")
        }
    }

    /// A page that answered nothing was ended but not loaded again. The spec has no
    /// wording for this case.
    static let endedNotLoaded =
        "the page did not answer in time and was ended; it was not loaded again, so that a form is not sent twice"

    /// A page that answers nothing would hold every later call up as well: it is
    /// loaded again. Not while a sign-in is open or the owner has the wheel, who may
    /// be at work in it.
    private func afterTimeout(_ run: BrowserRun, _ failure: Failure) async -> Failure {
        let instance = run.instance
        guard instance.closed == nil else { return instance.closed ?? failure }
        var isOwners: Bool { run.boundary.ownerMayRoam }
        guard !isOwners else { return failure }
        let ping = BrowserRun(instance, run.boundary, until: run.now() + .seconds(1), now: run.now, sleep: run.sleep)
        do {
            _ = try await ping.script("return 1")
            return failure
        } catch let late as Failure where late.code == .timeout {
            guard !isOwners else { return failure }
            switch run.boundary.restartPage() {
            case .cannot: return failure
            case .loadedAgain:
                return Failure(.timeout, "the page did not answer in time and was loaded again", notRun: failure.notRun)
            case .ended:
                return Failure(.timeout, Self.endedNotLoaded, notRun: failure.notRun)
            }
        } catch {
            return failure
        }
    }

    // MARK: - The page

    /// Waits for a page on its way, then makes sure that what is shown is the
    /// agent's to use.
    private func page(_ run: BrowserRun) async throws {
        // One that never ends loading is used as it is.
        let end = run.now() + min(.seconds(5), run.left / 3)
        while run.instance.webView.isLoading, run.now() < end { try await run.pause(.milliseconds(50)) }
        try checkPage(run)
    }

    private func checkPage(_ run: BrowserRun) throws {
        try run.check()
        if run.boundary.blockedURL != nil { throw blocked(run) }
        guard run.boundary.shown?.host(percentEncoded: true) != nil else { throw Self.noPage }
        guard run.isOnGrantedPage else {
            throw Failure(.outsideGrant, "the browser shows a sign-in page, which is the owner's; open a page of the grant")
        }
    }

    private static let noPage = Failure(.failed, "no page is open that can be read; call open first")

    private func blocked(_ run: BrowserRun) -> Failure { outside(run.boundary.blockedURL) }

    private func outside(_ url: URL?) -> Failure {
        // A host is the page's word too, unless it is spelled like one.
        let host = url?.host(percentEncoded: true).flatMap(BrowserDomain.normalized)
        return Failure(.outsideGrant, "\(host ?? "that address") is outside what the owner granted; ask for it with browser_request")
    }

    /// Calls what `BrowserOutline.js` offers.
    private func call(
        _ name: String, _ args: [(String, Any)], _ run: BrowserRun, in frame: WKFrameInfo? = nil, limit: Duration? = nil
    ) async throws -> [String: Any]? {
        let body = """
            if (globalThis.__wt?.ready !== true) return { error: 'missing' };
            return __wt.\(name)(\(args.map { $0.0 }.joined(separator: ", ")));
            """
        return try await run.script(body, Dictionary(uniqueKeysWithValues: args), in: frame, limit: limit) as? [String: Any]
    }

    // MARK: - open

    private struct OpenArguments: Decodable { let url: String }

    private func open(_ args: OpenArguments, _ run: BrowserRun, _ grant: LiveGrant) async throws -> Answer {
        guard let url = URL(string: args.url), ["http", "https"].contains(url.scheme?.lowercased()), let host = url.host(percentEncoded: true),
              !host.isEmpty else { throw Failure(.badArgs, "open takes a web address that starts with https:// or http://") }
        try run.check()
        try checkOpen(url, in: run.boundary)
        // No script of the page before has a say in this: it may never answer.
        let settle = BrowserSettle(run, watched: nil)
        let load = run.boundary.load(url)
        do {
            try await settle.loaded(load)
        } catch let failure as Failure where failure.code == .timeout {
            run.boundary.stopLoad(load)
            throw failure
        }
        try checkPage(run)
        run.instance.facts.didOpen()
        await beforeAnswer()
        try checkPage(run)
        return .fields(address(run))
    }

    /// The agent opens pages of the grant only, also while the owner may go anywhere, and
    /// hears of it at once. With the agent's wheel the boundary refuses the page itself.
    private func checkOpen(_ url: URL, in boundary: BrowserBoundary) throws {
        if boundary.ownerMayRoam, !boundary.isGranted(url) { throw outside(url) }
    }

    /// The same before the call waits for the wheel.
    private func checkOpen(_ req: BrowserWire.Request, on instance: BrowserInstance) throws {
        guard req.cmd == Command.open, let boundary = instance.boundary as? BrowserBoundary else { return }
        let args: OpenArguments = try arguments(req, "open takes url")
        if let url = URL(string: args.url), BrowserBoundary.isWeb(url) { try checkOpen(url, in: boundary) }
    }

    /// Of the page shown, after `checkPage`. The view may already have the address
    /// of one on its way, which can be a sign-in's.
    private func address(_ run: BrowserRun) -> Fields {
        let view = run.instance.webView
        let url = run.covers(view.url) ? view.url : run.boundary.shown
        return ["url": .string(url?.absoluteString ?? ""), "title": .string(String((view.title ?? "").prefix(1000)))]
    }

    // MARK: - read

    private struct ReadArguments: Decodable {
        enum Mode: String, Decodable { case outline, aria, text, tables, links }

        let mode: Mode?
        let find: String?
        let offset: Int?
        let maxChars: Int?

        enum CodingKeys: String, CodingKey {
            case mode, find, offset
            case maxChars = "max_chars"
        }
    }

    private func read(_ args: ReadArguments, _ run: BrowserRun) async throws -> Answer {
        try await page(run)
        let mode = args.mode ?? .outline
        // What the owner types is his. One that ends meanwhile changes nothing here, and
        // none opens: `login_open` waits for this command.
        let hides = run.instance.signin?.state == .open
        var text = try await BrowserPageReader(run: run) { [self] in
            try await readDocument(mode.rawValue, hides: hides, run, $0, $1)
        }.text()
        guard var read = text else { throw Self.noPage }
        text = nil
        try checkPage(run)
        if let find = args.find, !find.isEmpty { read = Self.matches(find, in: read, blocks: mode == .text) }
        if try await BrowserPageReader(run: run).hasHiddenFrame() { read += "\n\n[a frame of another site is hidden on this page]" }
        // The look may have waited: the text is of the page still shown, or of none.
        await beforeAnswer()
        try checkPage(run)
        let all = Array(read.unicodeScalars)
        let from = min(args.offset ?? 0, all.count)
        let until = min(from + min(args.maxChars ?? 4000, all.count), all.count)
        var part = String.UnicodeScalarView()
        part.append(contentsOf: all[from..<until])
        var fields: Fields = ["text": .string(String(part)), "total_chars": .int(Int64(all.count))]
        if until < all.count { fields["next_offset"] = .int(Int64(until)) }
        // A file always holds the whole text.
        return .text(read, fields)
    }

    /// The refs of a document go on where those of the one before ended; it starts
    /// anew when it is shown again.
    private func readDocument(
        _ mode: String, hides: Bool, _ run: BrowserRun, _ frame: WKFrameInfo?, _ limit: Duration?
    ) async throws -> [String: Any]? {
        let instance = run.instance
        let page = run.boundary.loads.committed
        let refs = ["page": page, "outline": instance.refs.outline, "aria": instance.refs.aria]
        let args: [(String, Any)] = [("mode", mode), ("isMain", frame == nil), ("turn", refs), ("hide", hides)]
        let found = try await call("read", args, run, in: frame, limit: limit)
        guard frame == nil, let given = found?["refs"] as? [String: Any] else { return found }
        instance.refs = (
            page, max(instance.refs.outline, given["outline"] as? Int ?? 0), max(instance.refs.aria, given["aria"] as? Int ?? 0)
        )
        return found
    }

    /// Of a text the paragraphs that have `find` in them; of a list its lines, with
    /// the two on either side.
    static func matches(_ find: String, in text: String, blocks: Bool) -> String {
        func has(_ part: String) -> Bool { part.range(of: find, options: [.caseInsensitive, .diacriticInsensitive]) != nil }
        if blocks { return text.components(separatedBy: "\n\n").filter(has).joined(separator: "\n\n") }
        let lines = text.components(separatedBy: "\n")
        var kept: [String] = []
        var last = -1
        for (index, line) in lines.enumerated() where has(line) {
            let from = max(index - 2, last + 1), until = min(index + 2, lines.count - 1)
            guard from <= until else { continue }
            if last >= 0, from > last + 1 { kept.append("…") }
            kept += lines[from...until]
            last = until
        }
        return kept.joined(separator: "\n")
    }

    // MARK: - act

    private struct ActArguments: Decodable {
        enum Action: String, Decodable { case click, type, press, select }

        let ref: String
        let action: Action
        let text: String?

        @MainActor
        func check() throws {
            guard ref.wholeMatch(of: #/o\d{1,9}|(f\d{1,6})?e\d{1,9}/#) != nil else {
                throw Failure(.badArgs, "a ref looks like o12 or e12; read gives them")
            }
            switch action {
            case .click: break
            case .type:
                guard let text, !text.isEmpty, text.count <= typeLimit else {
                    throw Failure(.badArgs, "type takes a text of at most \(typeLimit) characters")
                }
            case .press:
                guard let text, BrowserInput.key(named: text) != nil else {
                    throw Failure(.badArgs, "press takes one character or Enter, Tab, Escape, Space, Backspace, Delete, Home, End, "
                        + "PageUp, PageDown or an arrow such as ArrowDown, with Shift+ before it or not")
                }
            case .select:
                guard text != nil else { throw Failure(.badArgs, "select takes the option's text or value") }
            }
        }
    }

    private func act(_ args: ActArguments, _ run: BrowserRun) async throws -> Answer {
        defer { run.instance.acted = nil }
        do {
            return try await perform(args, run)
        } catch let failure as Failure {
            throw run.instance.withActed(Self.unsent(failure, run))
        }
    }

    /// The time that ran out before any click, key or choice went to the page: the
    /// command did not run, though the page's answer was not waited for.
    private static func unsent(_ failure: Failure, _ run: BrowserRun) -> Failure {
        guard failure.code == .timeout, failure.notRun == nil, run.instance.acted == nil else { return failure }
        return Failure(.timeout, failure.message, notRun: true)
    }

    private func perform(_ args: ActArguments, _ run: BrowserRun) async throws -> Answer {
        try await page(run)
        try await unhidden(run)
        guard run.instance.webView.window != nil else { throw BrowserInput.noWindow }
        let page = run.boundary.loads.committed
        let settle = BrowserSettle(run, watched: try await BrowserSettle.activity(run, start: true, limit: run.left / 3))
        let (text, isSelect) = (args.text ?? "", args.action == .select)
        // This call is the choice itself.
        if isSelect { run.instance.acted = .unheard }
        let place = try await done(
            isSelect ? "select" : "locate", [("ref", args.ref), ("how", isSelect ? text : args.action.rawValue)], run
        )
        let view = run.instance.webView
        var point = try Self.point(place, in: view)
        let isPlain = place["isPlain"] as? Bool ?? false
        var mayMove = false
        switch args.action {
        case .click:
            point = try await lastAim(args.ref, args.action, run)
            try ready(run, page, isFirst: true)
            try BrowserInput.click(point, in: run.instance)
            run.instance.acted = .unheard
            mayMove = !isPlain
        case .type:
            point = try await lastAim(args.ref, args.action, run)
            try ready(run, page, isFirst: true)
            try BrowserInput.click(point, in: run.instance)
            run.instance.acted = .unheard
            try await type(text, args.ref, run, page)
            mayMove = text.contains { BrowserInput.key(for: $0).characters == "\r" }
        case .press:
            guard let key = BrowserInput.key(named: text) else { break }
            try await press(key, args.ref, run, page)
            mayMove = key.characters == "\r" || (key.characters == " " && !isPlain)
        case .select:
            run.instance.acted = .done
        }
        // Not when the owner or the page itself went on meanwhile: the point is of the page before.
        if run.boundary.loads.committed == page {
            run.instance.facts.didAct("\(args.action.rawValue) \(args.ref)", at: point, in: view.bounds.size)
        }
        do {
            return try await rest(settle, mayMove: mayMove, at: point, run)
        } catch let failure as Failure where failure.code == .outsideGrant {
            // The page that is left or blocked looks as if nothing was done.
            throw Failure(.outsideGrant, "\(BrowserActed.done.words); \(failure.message)")
        }
    }

    /// After the click or the key: what came of it.
    private func rest(_ settle: BrowserSettle, mayMove: Bool, at point: CGPoint, _ run: BrowserRun) async throws -> Answer {
        let changed = try await settle.rest(mayMove: mayMove)
        await beforeAnswer()
        try checkActed(run)
        if let refused = settle.refusedWindow { throw outside(refused) }
        var fields = address(run)
        fields["changed"] = .bool(changed)
        fields["point"] = .object(["x": .double(point.x.rounded()), "y": .double(point.y.rounded())])
        return .fields(fields)
    }

    private func checkActed(_ run: BrowserRun) throws {
        if run.boundary.blockedURL == nil, run.boundary.shown != nil, !run.isOnGrantedPage {
            throw Failure(.outsideGrant, "the browser now shows a sign-in page, which is the owner's")
        }
        try checkPage(run)
    }

    /// Asked right before each event, with nothing to wait for in between: an event
    /// goes to the page its place was worked out on, and within the command's time.
    /// Before the first one no click or key was sent, though the page may have scrolled.
    private func ready(_ run: BrowserRun, _ page: Int, isFirst: Bool = false) throws {
        beforeInput()
        if run.left <= .zero { throw Failure(.timeout, "the time was up before the command acted", notRun: isFirst ? true : nil) }
        try run.check()
        guard run.boundary.loads.committed == page, run.boundary.blockedURL == nil else { throw Self.gone }
    }

    private static let gone = Failure(.badArgs, "ref gone, read again")

    /// A page of the grant may keep a frame of another site where the agent's script
    /// cannot see it; then it does nothing there.
    private static let hidden = Failure(
        .failed, "this page hides a frame of another site: ask the owner to do this step", notRun: true
    )

    /// Asked first, and again right before the event: finding the element, scrolling
    /// to it and focusing it all give the page time to mount such a frame.
    /// Returns WebKit's frames as they were looked at, where the world cannot see
    /// closed roots; nil where it can.
    @discardableResult
    private func unhidden(_ run: BrowserRun) async throws -> [String]? {
        guard let look = try await BrowserPageReader(run: run).lookForHiddenFrame() else { return nil }
        if look.isHidden { throw Self.hidden }
        return look.frames
    }

    /// Asked right before the last look at the point or the keyboard: any frame that
    /// came, went or loaded since the look for a hidden one, where the agent's script
    /// cannot see it, closes the act. The last look itself stays the last call into
    /// the page before the event.
    private func unchanged(_ frames: [String]?, _ run: BrowserRun) async throws {
        guard let frames else { return }
        guard try await BrowserPageReader(run: run).frames() == frames else { throw Self.hidden }
    }

    /// `sent`: a click or a key of this command went to the page already. `force`
    /// gives the element the keyboard; without it, only asks whether it has it, and
    /// not a frame the agent's script cannot enter. A text asks that with each `keys`
    /// call, before each part and while it waits for one to arrive. `action` asks
    /// first what `locate` and `aimAt` ask of the element. Returns whether the
    /// keyboard was moved, which runs the page's focus handlers.
    @discardableResult
    private func focus(
        _ ref: String, _ run: BrowserRun, sent: Bool, force: Bool = true, action: ActArguments.Action? = nil
    ) async throws -> Bool {
        var args: [(String, Any)] = [("ref", ref), ("force", force)]
        if let action { args.append(("action", action.rawValue)) }
        let state = try await done("focus", args, run, sent: sent)
        guard state["focused"] as? Bool == true else { throw Self.keyless }
        return state["moved"] as? Bool == true
    }

    /// A lone key. Giving the element the keyboard runs the page's focus handlers: from
    /// the moment that script goes out the command may have done something, so nothing
    /// after it says "not run". One that found the keyboard there already moved nothing.
    private func press(_ key: BrowserInput.Key, _ ref: String, _ run: BrowserRun, _ page: Int) async throws {
        await beforeFocus()
        // The time may be up already, and then the script does not go out.
        try run.check()
        run.instance.acted = .unheard
        let moved = try await focus(ref, run, sent: false, action: .press)
        if !moved { run.instance.acted = nil }
        do {
            await beforeAct()
            let frames = try await unhidden(run)
            await beforeAim()
            try await unchanged(frames, run)
            await beforeLastAim()
            // The last word before the key: where the keyboard is now.
            try await focus(ref, run, sent: moved, force: false, action: .press)
        } catch let failure as Failure where moved && failure.notRun == true {
            throw Failure(failure.code, failure.message)
        }
        try ready(run, page)
        try BrowserInput.press(key, in: run.instance)
        run.instance.acted = .unheard
    }

    /// The last looks before the first click: for a frame hidden meanwhile, then at the
    /// point. The aim is the last call into the page; only `ready` comes between it and
    /// the event.
    private func lastAim(_ ref: String, _ action: ActArguments.Action, _ run: BrowserRun) async throws -> CGPoint {
        await beforeAct()
        let frames = try await unhidden(run)
        await beforeAim()
        try await unchanged(frames, run)
        await beforeLastAim()
        return try await aim(ref, action, run)
    }

    /// The point to click at, asked once more after everything the act waited for:
    /// meanwhile the page may have put a frame of another site there, or moved it.
    private func aim(_ ref: String, _ action: ActArguments.Action, _ run: BrowserRun) async throws -> CGPoint {
        try Self.point(try await done("aimAt", [("ref", ref), ("how", action.rawValue)], run), in: run.instance.webView)
    }

    /// A place the page gave, in the view's points.
    private static func point(_ place: [String: Any], in view: WKWebView) throws -> CGPoint {
        let scale = view.pageZoom * view.magnification
        let point = CGPoint(x: (place["x"] as? Double ?? 0) * scale, y: (place["y"] as? Double ?? 0) * scale)
        guard point.x.isFinite, point.y.isFinite else { throw noPage }
        return point
    }

    private static func foreign(sent: Bool) -> Failure {
        Failure(.failed, "that is a frame of another site", notRun: sent ? nil : true)
    }

    private static let keyless = Failure(.failed, "the element does not take the keyboard")

    /// How far a text has come, and on which page.
    private struct Typing {
        let page: Int
        let leaving: Int
        /// The length of the text.
        let count: Int
        var sent = 0
        /// How many of them the page saw reach the element, as it last said.
        var arrived = 0
        /// Whether more of them may have: the page was not heard to the end.
        var isOpen = false
        /// Off once the page kept the end of a key to itself: no use to wait for the next.
        var waitsForEnd = true

        /// What a crash finds done.
        var acted: BrowserActed {
            if arrived == count { return .done }
            return sent == 0 || sent == count ? .unheard : .typed(arrived, of: count)
        }

        @MainActor
        func isThere(_ run: BrowserRun) -> Bool {
            run.boundary.loads.leaving == leaving && run.boundary.loads.committed == page
        }
    }

    /// A key counts as typed only when the page saw it reach the element; the next
    /// ones are sent after that, while the element has the keyboard and its page stays.
    /// What the element makes of them is the page's matter. The last key may move the
    /// keyboard or the page: that is what a code field or an Enter is for.
    private func type(_ text: String, _ ref: String, _ run: BrowserRun, _ page: Int) async throws {
        try await focus(ref, run, sent: true)
        let keys = text.map { BrowserInput.key(for: $0) }
        var typing = Typing(page: page, leaving: run.boundary.loads.leaving, count: keys.count)
        _ = try await done("caretToEnd", [("ref", ref)], run)
        do {
            while typing.sent < keys.count {
                var state: [String: Any]
                repeat {
                    while run.boundary.mayLeave { try await run.pause(.milliseconds(2)) }
                    state = try await done("keys", [("ref", ref), ("isNext", true)], run, sent: true)
                } while run.boundary.mayLeave
                guard state["target"] as? String == "ok" else { throw Self.foreign(sent: true) }
                guard state["focused"] as? Bool == true, typing.isThere(run) else { throw typing.sent == 0 ? Self.keyless : Self.gone }
                // Focus is checked before every key: the text may be a secret, and a page
                // may give the keyboard to a frame of another site after any key.
                try ready(run, page)
                try BrowserInput.press(keys[typing.sent], in: run.instance)
                (typing.sent, typing.isOpen) = (typing.sent + 1, true)
                run.instance.acted = typing.acted
                try await arrive(1, isLast: typing.sent == keys.count, ref, &typing, run)
            }
        } catch {
            // Anything but a refusal of the command's own is a page that left.
            let code = (error as? Failure)?.code ?? .badArgs
            guard typing.sent > 0, code == .badArgs || code == .timeout else { throw error }
            let typed = "\(typing.arrived) of \(keys.count) characters were typed"
            if code == .timeout { throw Failure(.timeout, "the time was up; at least \(typed)") }
            if run.boundary.loads.committed != page { throw Failure(.badArgs, "ref gone, read again; at least \(typed)") }
            let soFar = typing.isOpen ? "at least " + typed : typed
            let reason = typing.isThere(run) ? "the page moved the keyboard away or replaced the element" : "the page began to load another one"
            throw Failure(.failed, "\(reason); \(soFar), read again")
        }
    }

    /// Returns when the page is through with the last `count` keys and all went to the
    /// element, else throws. A script may overtake a key, so one the page has not seen
    /// is lost only after a second in which it answers and nothing more comes.
    private func arrive(_ count: Int, isLast: Bool, _ ref: String, _ typing: inout Typing, _ run: BrowserRun) async throws {
        var (last, since) = ([0, 0], keyClock())
        let before = typing.sent - count
        while run.boundary.loads.committed == typing.page {
            guard isLast || typing.isThere(run) else { throw Self.gone }
            let answer: [String: Any]?
            do {
                answer = try await call("keys", [("ref", ref), ("isNext", false)], run, limit: .seconds(1))
            } catch where isLast && !(error is Failure) && !typing.isThere(run) {
                return
            }
            guard run.boundary.loads.committed == typing.page else { break }
            if let answer {
                guard let taken = answer["taken"] as? Int, let over = answer["over"] as? Int else { throw Self.gone }
                typing.arrived = before + min(taken, count)
                run.instance.acted = typing.acted
                // A last key that was taken may move the keyboard there: only what would follow is refused.
                // One that cannot be entered but is of the grant by its address counts as away, as before.
                if answer["target"] as? String == "foreign", !(isLast && taken >= count) { throw Self.foreign(sent: true) }
                typing.isOpen = taken < count
                let isRight = taken >= count && (isLast || answer["focused"] as? Bool == true)
                // The end of a last key that moved the keyboard into a frame the script
                // cannot enter goes there: the agent's script does not hear it, the
                // frame's page may (one keyup, no default action).
                let isEndUnheard = isLast && answer["target"] as? String != "ok"
                if isRight, over >= count || !typing.waitsForEnd || isEndUnheard { return }
                if last != [taken, over] {
                    (last, since) = ([taken, over], keyClock())
                } else if since.duration(to: keyClock()) >= .seconds(1) {
                    typing.isOpen = false
                    guard isRight else { throw Self.gone }
                    // It went to a frame of another origin, or the page dropped its listeners.
                    typing.waitsForEnd = false
                    waitedInVain()
                    return
                }
            } else {
                // It is busy: the keys wait there too.
                since = keyClock()
            }
            try await run.pause(.milliseconds(2))
        }
        // What the last key was for; before it, the text has lost its page.
        guard isLast else { throw Self.gone }
    }

    /// A call that may say in one word why it did nothing.
    private func done(_ name: String, _ args: [(String, Any)], _ run: BrowserRun, sent: Bool = false) async throws -> [String: Any] {
        // Refs are for the page they were read on.
        guard run.instance.refs.page == run.boundary.loads.committed else { throw Self.gone }
        guard let state = try await call(name, args, run) else { throw Self.noPage }
        switch state["error"] as? String {
        case nil: return state
        case "gone": throw Self.gone
        case "disabled": throw Failure(.failed, "the element is disabled")
        case "hidden": throw Failure(.failed, "the element is not visible; read again")
        case "covered": throw Failure(.failed, "something on the page lies over the element; read again")
        // A refusal after the keyboard was moved: the page's focus handlers ran.
        case "foreign": throw Self.foreign(sent: sent || state["moved"] as? Bool == true)
        case "textless": throw Failure(.badArgs, "the element takes no text")
        case "select": throw Failure(.badArgs, "use the action select with the option's text")
        case "picker": throw Failure(.badArgs, "a color field opens a window of the Mac; use eval")
        case "optionless": throw Failure(.badArgs, "the element is not a list to select from")
        case "option": throw Failure(.badArgs, "the list has no such option; read again")
        default: throw Self.noPage
        }
    }

    // MARK: - eval

    private struct EvalArguments: Decodable { let js: String }

    /// The value of an expression, or of what a function body returns. It comes
    /// back as JSON made in the page, where a value that has none throws.
    /// Asks the owner about the script of `req` (spec §6) and returns the question
    /// once the answer is Run once. What needs no question is refused at once: a page
    /// that is not the agent's, the owner's wheel, a script too long to read, another
    /// question that is open.
    private func ask(_ req: BrowserWire.Request, on instance: BrowserInstance, grantID: Int64) async throws -> BrowserQuestion {
        let args: EvalArguments = try arguments(req, "eval takes js")
        guard let boundary = instance.boundary as? BrowserBoundary else { throw Failure(.failed, "the browser has no boundary") }
        try checkPage(BrowserRun(instance, boundary, until: .now + budget(req.cmd), duringSignin: .never))
        guard instance.wheel.isFree else { throw Self.wheelRefusal(instance) }
        guard args.js.unicodeScalars.count <= BrowserQuestion.scriptLimit else {
            throw Failure(.badArgs, "the script is too long for the owner to read; the limit is 10,000 characters")
        }
        guard instance.question == nil else { throw Failure(.failed, "another script is waiting for the owner") }
        let question = instance.ask(args.js, host: boundary.shown?.host(percentEncoded: true) ?? "", grantID: grantID)
        asked(question)
        switch await question.answer() {
        case .runOnce: return question
        case .doNotRun: throw Failure(.failed, "the owner did not allow this script")
        case let .withdrawn(why): throw instance.closed ?? why
        }
    }

    /// The script runs only on the host it was asked about, and only while the agent
    /// has the wheel: checked right before each send, after the last wait. The grant
    /// is checked with every command's.
    private func checkApproved(_ question: BrowserQuestion, _ run: BrowserRun) throws {
        guard run.boundary.shown?.host(percentEncoded: true)?.lowercased() == question.host.lowercased() else {
            throw BrowserInstance.pageChanged
        }
        guard run.instance.wheel.holder == .agent else {
            throw Failure(.ownerWheel, "the owner is using the browser, try again later", notRun: true)
        }
    }

    private func eval(_ js: String, _ run: BrowserRun, _ script: ScriptStart) async throws -> Answer {
        try await page(run)
        await beforeScript()
        try script.approved(run)
        // What it leaves behind in the document may move the page later.
        let ranBefore = run.boundary.scriptRan
        // Marked as it goes out, after the run's last check: a time up before then sent nothing.
        let begin = {
            script.hasBegun = true
            run.beginScript()
        }
        let trimmed = js.trimmingCharacters(in: CharacterSet.whitespacesAndNewlines.union(CharacterSet(charactersIn: ";")))
        let value: Any?
        do {
            value = try await run.script(Self.evalBody("(\n\(trimmed)\n)"), sending: begin)
        } catch let error as WKError where Self.message(error)?.hasPrefix("SyntaxError") ?? false {
            // Every error of the script itself is caught inside, so it did not parse,
            // and nothing of it ran. WebKit has other exceptions, after which it did.
            // Its mark goes; the body is marked only once it is sent. The page may have
            // changed since, so the owner's Run once is checked again.
            run.scriptDidNotRun(ranBefore: ranBefore)
            script.hasBegun = false
            await beforeScript()
            try script.approved(run)
            do {
                value = try await run.script(Self.evalBody("{\n\(js)\n}"), sending: begin)
            } catch let error as WKError where error.code == .javaScriptExceptionOccurred {
                throw Failure(.failed, String((Self.message(error) ?? "the script does not parse").prefix(2000)))
            }
        }
        guard let answer = value as? [String: Any] else { throw Self.noPage }
        if let error = answer["error"] as? String { throw Failure(.failed, error) }
        guard let json = answer["json"] as? String else { throw Self.noPage }
        return .text(json, ["json": .string(json)])
    }

    private static func message(_ error: WKError) -> String? {
        error.code == .javaScriptExceptionOccurred ? error.userInfo["WKJavaScriptExceptionMessage"] as? String : nil
    }

    /// What runs is held by the page until it is over: WebKit ends a call whose
    /// promise nothing refers to any more, whenever it next collects garbage.
    private static func evalBody(_ work: String) -> String {
        """
        if (globalThis.__wt?.ready !== true) return null;
        const pack = value => {
          const json = JSON.stringify(value);
          if (json?.length > 64e6) throw new Error('the value is too large');
          return { json: json ?? (value === undefined ? 'undefined' : String(value).slice(0, 2000)) };
        };
        let running;
        try {
          running = (async () => \(work))();
          __wt.hold(running);
          return pack(await running);
        } catch (error) {
          let text = 'the script failed';
          try { text = String(error); } catch { /* its own toString throws */ }
          return { error: text.slice(0, 2000) };
        } finally {
          __wt.release(running);
        }
        """
    }

    // MARK: - screenshot

    static let changedWhileTaken = Failure(.failed, "the page changed while the picture was taken: take it again")

    /// Every frame the main document's script cannot enter is hidden while the picture
    /// is taken, and grey in it, granted frames of another origin included. Their
    /// rectangles are read before and after the picture; when they differ, a frame
    /// showed meanwhile, or one is hidden where the world of the scripts cannot see,
    /// no picture goes out. The frames get their own style back on every way out, a
    /// stopped browser's page aside, which is gone. Nothing is written before all of
    /// that has passed, so a call that fails leaves no file.
    private func screenshot(_ run: BrowserRun, _ grant: LiveGrant) async throws -> Answer {
        try await page(run)
        let page = run.boundary.loads.committed
        let view = run.instance.webView
        let reader = BrowserPageReader(run: run)
        if try await reader.hasHiddenFrame() { throw Self.hidden }
        let viewport = view.bounds.size
        let (before, image, after) = try await pictureWithFramesHidden(run)
        if try await reader.hasHiddenFrame() { throw Self.hidden }
        try checkPage(run)
        guard run.boundary.loads.committed == page else { throw Failure(.failed, "the page changed meanwhile; take the screenshot again") }
        guard before == after, view.bounds.size == viewport else { throw Self.changedWhileTaken }
        guard let painted = paint(image, after, viewport),
              let picture = painted.cgImage(forProposedRect: nil, context: nil, hints: nil) else {
            throw Failure(.failed, "the page gave no picture")
        }
        guard let png = await Task.detached(operation: {
            NSBitmapImageRep(cgImage: picture).representation(using: .png, properties: [:])
        }).value else { throw Failure(.failed, "the picture could not be written as PNG") }
        return .fields(["path": .string(try await write(png, "shot", "png", grant, run))])
    }

    /// The first read of the frames, the picture with them hidden, the second read.
    /// The frames are shown again before it returns or throws.
    private func pictureWithFramesHidden(_ run: BrowserRun) async throws -> ([CGRect], NSImage, [CGRect]) {
        var isShown = true
        do {
            let before = try await closedFrames(run, else: Self.noPage)
            isShown = false
            let isHidden = try await run.script("if (globalThis.__wt?.ready !== true) return null; return __wt.hideShut(0)") as? Bool == true
            await beforeShot()
            let image = try await snapshot(run)
            let after = try await closedFrames(run, else: Self.changedWhileTaken)
            let isHeld = try await showFrames(run)
            isShown = true
            guard isHidden, isHeld else { throw Self.changedWhileTaken }
            return (before, image, after)
        } catch {
            if !isShown { await showFramesAfterAFailure(run) }
            throw error
        }
    }

    /// The frames' style back after a failure, with time of its own: the command's may
    /// be over. A stopped browser's page is gone, and the frames with it.
    private func showFramesAfterAFailure(_ run: BrowserRun) async {
        guard run.instance.closed == nil else { return }
        let own = BrowserRun(run.instance, run.boundary, until: run.now() + Self.showBudget, now: run.now, sleep: run.sleep)
        do {
            _ = try await showFrames(own)
        } catch {
            BrowserSocketServer.log.error(
                "agent browser: the frames of a failed screenshot were not shown again: \(error.localizedDescription)"
            )
        }
    }

    static let showBudget: Duration = .seconds(2)

    /// Gives the hidden frames their own style back; false when one showed meanwhile.
    private func showFrames(_ run: BrowserRun) async throws -> Bool {
        try await run.script("if (globalThis.__wt?.ready !== true) return null; return __wt.showShut()") as? Bool == true
    }

    private func snapshot(_ run: BrowserRun) async throws -> NSImage {
        let view = run.instance.webView
        do {
            guard let taken: NSImage = try await run.wait(nil, { done in
                view.takeSnapshot(with: nil) { image, error in
                    done(image.map { .success($0) } ?? .failure(error ?? Failure(.failed, "the page gave no picture")))
                }
            }) else { throw Failure(.failed, "the page gave no picture") }
            return taken
        } catch {
            if !(error is Failure) { try await run.pause(.milliseconds(200)) }
            throw error
        }
    }

    /// The frames of `__wt.closedFrames()`, in the view's points. A page that gives no
    /// answer, or one that is no list of rectangles, gets no picture: `failure` says why.
    private func closedFrames(_ run: BrowserRun, else failure: Failure) async throws -> [CGRect] {
        let found = frameReply(try await run.script("if (globalThis.__wt?.ready !== true) return null; return __wt.closedFrames()"))
        guard let list = found as? [Any] else { throw failure }
        let view = run.instance.webView
        let scale = view.pageZoom * view.magnification
        return try list.map { item in
            guard let rect = item as? [Any], rect.count == 4 else { throw failure }
            let values = try rect.map { value in
                guard let number = value as? NSNumber, number.doubleValue.isFinite else { throw failure }
                return CGFloat(number.doubleValue) * scale
            }
            return CGRect(x: values[0], y: values[1], width: values[2], height: values[3])
        }
    }
}
