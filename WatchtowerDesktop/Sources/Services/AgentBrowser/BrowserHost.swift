import Foundation
import GRDB
import os
import WebKit

/// Answers the commands that need a browser, all but `ensure`, `install_grant`
/// and `status`, which the host answers itself.
///
/// `handle` is called in arrival order and is not inside the browser's queue: a
/// command that drives the page goes through `instance.enqueue`, and one that
/// first waits for something else (the owner's wheel) waits before that. The
/// task is cancelled when the client leaves: a call still waiting is dropped, a
/// running one finishes and its answer goes nowhere.
@MainActor
protocol BrowserCommandHandler: AnyObject {
    func handle(_ req: BrowserWire.Request, on instance: BrowserInstance) async -> BrowserWire.Response
}

/// The agent browsers of this workspace: the socket the `watchtower browser`
/// CLI talks to, one `BrowserInstance` per session, chat or connect run, and the end
/// of their grants.
///
/// A grant lives only as long as the browser it was filed for. The app alone
/// ends grants: when a browser closes (Stop, its session or chat is gone, its
/// switch went off, it crashed twice) and, at start, for every browser that no
/// longer exists. An end the database refused stays owed and is tried again.
///
/// A connect run has no row that says whether it is live: the app registers it here and
/// ends it here (`registerConnectRun`). Its browser is its only one: when that closes,
/// the run is ended too.
@MainActor
final class BrowserHost {
    /// How often the database is read again: other processes write it, and this
    /// one is not told.
    struct Timing {
        /// With a browser open or an end owed.
        var busy: Duration = .seconds(2)
        var idle: Duration = .seconds(30)
    }

    /// The seams tests and later parts replace.
    struct Parts {
        /// Nil: `commands`.
        var handler: BrowserCommandHandler?
        /// Nil: the real one.
        var makeBoundary: ((BrowserInstance) -> BrowserBoundaryApplying)?
        var makeDataStore: () -> WKWebsiteDataStore = { .nonPersistent() }
        var peerUID: @Sendable (Int32) -> uid_t? = BrowserSocketServer.peerUID
        var helloTimeout: TimeInterval = BrowserWire.helloTimeout
        var timing = Timing()
        /// Counts the owner's pause at the wheel and the agent's wait for it.
        var wheelClock: any Clock<Duration> = ContinuousClock()
        /// nil leaves the pages without a window.
        var placement: BrowserPlacement? = .shared
        /// Gets the number of a grant's cookies that were not valid, never a name.
        var onInvalidCookies: (Int) -> Void = { log.error("agent browser: cookies not installed, not valid: \($0)") }
    }

    let folders: BrowserGrantFolders
    let commands = BrowserCommands()

    private let dbPath: String
    private let store: BrowserGrantStore
    private let identity: BrowserIdentity
    let connectRuns = BrowserConnectRuns()
    /// The browser of a connect run closed although nobody called `endConnectRun`: the
    /// owner closed it or gave a retired one back, it crashed twice, or its sealed page
    /// could not be ended. The run is ended by then, its grant's row soon after.
    ///
    /// Called right where the browser closes: before `unsealConnectRun`, the wheel's
    /// give-back, the crash delegate or Stop returns. The receiver must not assume that a
    /// call of its own has finished.
    var onConnectRunEnded: ((Int64) -> Void)?
    private let clock: () -> Date
    private let parts: Parts
    private var server: BrowserSocketServer?
    private var instances: [BrowserKey: BrowserInstance] = [:]
    /// Rows still to be ended, by instance id: those of a grant id below the
    /// value. All of them for a closed browser.
    private var owed: [String: Int64] = [:]
    /// Grants that are over: their row is still to be ended or their folder to
    /// be removed.
    private var over: Set<Int64> = []
    private var calls: [UUID: [UUID: Task<Void, Never>]] = [:]
    private var listeners: [UUID: AsyncStream<Void>.Continuation] = [:]
    private var starting: Task<Void, Never>?
    private var watching: Task<Void, Never>?
    private var ticking: Task<Void, Never>?

    init(dbPath: String, store: BrowserGrantStore, clock: @escaping () -> Date = Date.init, parts: Parts = Parts()) {
        self.dbPath = dbPath
        self.store = store
        self.clock = clock
        self.parts = parts
        identity = BrowserIdentity(pool: store.pool, dbPath: dbPath, connectRuns: connectRuns)
        folders = BrowserGrantFolders(dbPath: dbPath)
    }

    // MARK: - Lifecycle

    /// Takes the socket, ends the grants of browsers that died with the last run,
    /// then lets clients in (they wait meanwhile). Throws when another app already
    /// serves the workspace; nothing is touched then.
    func start() throws {
        guard server == nil else { return }
        let server = BrowserSocketServer(
            path: BrowserSocketServer.socketPath(databasePath: dbPath), lockFolder: folders.root,
            helloTimeout: parts.helloTimeout, peerUID: parts.peerUID, events: events()
        )
        try server.listen()
        self.server = server
        let store = store, folders = folders, now = clock()
        starting = Task { [weak self] in
            // Not detached: a `stop()` cancels it, so that a late sweep cannot end the
            // grants of a host that took the workspace over.
            let left = await Self.sweep(store, folders, at: now)
            guard let self, self.server === server else { return }
            over.formUnion(left)
            server.accept()
            watch()
            scheduleTick()
        }
    }

    /// Returns once `start()` lets clients in or, after a `stop()`, has given up.
    func started() async { await starting?.value }

    /// Closes every browser and the socket, for the app's quit. Only the folders
    /// go here: the rows are ended by the next start's sweep, so that a busy
    /// database cannot hold the quit up.
    func stop() {
        connectRuns.endAll()
        guard let server else { return }
        self.server = nil
        starting?.cancel()
        watching?.cancel()
        ticking?.cancel()
        (watching, ticking) = (nil, nil)
        server.stop()
        for instance in instances.values {
            instance.close(.init(.closed, "Watchtower is quitting"))
            if let grant = instance.grant { over.insert(grant.id) }
        }
        for grant in over { Self.remove(grant, folders) }
        instances = [:]
        changed()
    }

    /// Off the main thread. A failure is logged and does not keep clients out:
    /// no row of a dead browser can be used (its instance id is never reused),
    /// and the next `recheck` ends what is left; after a `stop()`, the next start
    /// does. Returns the grants whose folder could not be removed.
    nonisolated private static func sweep(
        _ store: BrowserGrantStore, _ folders: BrowserGrantFolders, at date: Date
    ) async -> Set<Int64> {
        do {
            try await store.sweep(liveInstanceIDs: [], at: date)
            return try folders.existing().subtracting(store.openGrantIDs()).filter { !remove($0, folders) }
        } catch is CancellationError {
            return []
        } catch {
            log.error("agent browser: ending the grants of the last run failed: \(error.localizedDescription)")
            return []
        }
    }

    // MARK: - Browsers

    func instance(for key: BrowserKey) -> BrowserInstance? { instances[key] }

    /// Fires when a browser opens, closes or gets a grant, and when a connect run
    /// ends with no browser to close: its panel waits for that too. Each read is a
    /// new stream; changes a slow reader missed arrive as one.
    var instancesChanged: AsyncStream<Void> {
        let (stream, continuation) = AsyncStream.makeStream(of: Void.self, bufferingPolicy: .bufferingNewest(1))
        let id = UUID()
        listeners[id] = continuation
        continuation.onTermination = { [weak self] _ in
            Task { @MainActor in self?.listeners[id] = nil }
        }
        return stream
    }

    private func changed() { listeners.values.forEach { $0.yield() } }

    /// The owner's Stop: closes the browser and ends its grant. The next request
    /// of the same session or chat gets a new browser and needs a new grant.
    func stopBrowser(_ key: BrowserKey) async {
        if close(key, .init(.closed, "the owner stopped the browser")) { reportEnd(key) }
        await settle()
    }

    /// How the grant got its cookies, as the CLI wrote it; nil when it cannot be read.
    func cookieSource(of grant: Int64) async -> String? {
        let store = store
        do {
            return try await store.cookieSource(grantID: grant)
        } catch {
            Self.log.error("agent browser: reading a grant failed: \(error.localizedDescription)")
            return nil
        }
    }

    /// Whether there was one to close. A connect run gets no second browser.
    @discardableResult
    private func close(_ key: BrowserKey, _ reason: BrowserWire.Failure) -> Bool {
        guard let instance = instances.removeValue(forKey: key) else { return false }
        if let run = key.connectRun { connectRuns.end(run) }
        instance.close(reason)
        owed[instance.id.uuidString] = .max
        if let grant = instance.grant { over.insert(grant.id) }
        changed()
        scheduleTick()
        return true
    }

    private func reportEnd(_ key: BrowserKey) {
        if let run = key.connectRun { onConnectRunEnded?(run) }
    }

    // MARK: - Connect runs

    /// Lets the helper of run `run` in, when it says `token`. Only the app calls this: no
    /// command of the socket reaches it. Call it before the helper starts.
    /// A live run keeps its first token. `agent` is the name of who works in its browser.
    func registerConnectRun(_ run: Int64, token: String, agent: String? = nil) {
        guard !connectRuns.register(run, token: token, agent: agent) else { return }
        Self.log.error("agent browser: connect run \(run) not registered: it is over, or its token is empty or another one")
    }

    /// The run is over; its browser stays for the owner alone, until he gives it back or
    /// closes it. Commands are refused from here on.
    func retireConnectRun(_ run: Int64) {
        connectRuns.retire(run)
        let key = BrowserKey.connect(run)
        instances[key]?.retire(Self.notLive(key))
    }

    /// The run is over with its browser and its grant, whatever it was doing.
    func endConnectRun(_ run: Int64) {
        connectRuns.end(run)
        if close(.connect(run), .init(.closed, "the connect run has ended")) {
            Task { await settle() }
        } else {
            changed()  // nothing to close, but the run's panel has to go
        }
    }

    /// Whether nothing of the run is left, a browser for the owner alone included.
    func isConnectRunOver(_ run: Int64) -> Bool { connectRuns.isEnded(run) }

    /// The owner does a step only he can do: see `BrowserInstance.seal`. The seal is kept
    /// for a live run without a browser, which gets a sealed one then. A run that is not
    /// live has no agent to hold back.
    func sealConnectRun(_ run: Int64) {
        guard connectRuns.setSealed(run, true) else { return }
        instances[.connect(run)]?.seal()
    }

    /// His step is over: its page ends and the wheel returns. A page that cannot be ended
    /// takes its browser with it.
    func unsealConnectRun(_ run: Int64) {
        connectRuns.setSealed(run, false)
        let key = BrowserKey.connect(run)
        guard let instance = instances[key], !instance.unseal() else { return }
        closeAndReport(key, .init(.closed, "the page of the owner's step could not be ended, so the browser was closed"))
    }

    func connectRunHasBrowser(_ run: Int64) -> Bool { instances[.connect(run)] != nil }

    private func closeAndReport(_ key: BrowserKey, _ reason: BrowserWire.Failure) {
        guard close(key, reason) else { return }
        reportEnd(key)
        Task { await settle() }
    }

    // MARK: - The end of a grant

    /// Ends the rows of closed browsers and those a newer grant left behind, then removes their
    /// folders. What fails stays owed.
    ///
    /// The writes are detached: a Stop or a check whose caller was cancelled still
    /// ends its rows. While one waits the browser is already closed, or the newer
    /// grant in force, so nothing of the old grant runs on.
    private func settle() async {
        let store = store, folders = folders, now = clock()
        for (id, bound) in owed {
            let ended = await Task.detached {
                await Self.attempt { try await store.endGrants(ofInstance: id, below: bound, at: now) }
            }.value
            guard let ended else { continue }
            // Meanwhile the browser may have closed or got a still newer grant.
            if owed[id] == bound { owed[id] = nil }
            over.formUnion(ended)
        }
        for id in over {
            let done = await Task.detached {
                await Self.attempt { try await store.endGrant(id: id, at: now) } != nil && Self.remove(id, folders)
            }.value
            if done { over.remove(id) }
        }
    }

    /// The result of ending rows; nil, logged, when the database refused.
    nonisolated private static func attempt<T: Sendable>(_ end: @Sendable () async throws -> T) async -> T? {
        do {
            return try await end()
        } catch {
            log.error("agent browser: ending a grant failed, will retry: \(error.localizedDescription)")
            return nil
        }
    }

    @discardableResult
    nonisolated private static func remove(_ grant: Int64, _ folders: BrowserGrantFolders) -> Bool {
        do {
            try folders.remove(grant)
            return true
        } catch {
            log.error("agent browser: removing a grant's folder failed: \((error as NSError).code)")
            return false
        }
    }

    // MARK: - Watching the database

    private struct Reading: Sendable {
        let open: Set<String>
        let standings: [BrowserKey: BrowserIdentity.Standing]
    }

    /// Reads the database again: closes browsers whose session, chat or switch is
    /// gone and ends rows no open browser stands for. Call it after changing a
    /// switch to have it act at once. A failed read closes nothing.
    func recheck() async {
        // A connect run ends through this host alone: the database knows nothing of it.
        let asked = instances.filter { $0.key.connectRun == nil }.mapValues(\.id)
        let identity = identity, store = store
        do {
            let reading = try await Task.detached {
                let open = try store.openInstanceIDs()
                let standings = try store.pool.read { db in
                    try asked.reduce(into: [:]) { $0[$1.key] = try identity.standing(of: $1.key, db) }
                }
                return Reading(open: open, standings: standings)
            }.value
            guard server != nil else { return }
            for (key, standing) in reading.standings where instances[key]?.id == asked[key] {
                switch standing {
                case .live: break
                case .gone: close(key, .init(.closed, "the session or chat of this browser has ended"))
                case .notBig, .off:
                    if let refusal = BrowserIdentity.refusal(standing, key) { close(key, refusal) }
                }
            }
            // An id in `open` was given out before the read; one that is not open
            // now never will be again.
            let live = Set(instances.values.map(\.id.uuidString))
            for id in reading.open.subtracting(live) { owed[id] = .max }
        } catch {
            Self.log.error("agent browser: reading the sessions failed: \(error.localizedDescription)")
        }
        await settle()
    }

    private func watch() {
        let pool = store.pool
        watching = Task { [weak self] in
            let tables = ["projects", "agent_browser_settings", "terminal_sessions", "chat_conversations"]
            let observation = ValueObservation.tracking(regions: tables.map { Table($0) }) { _ in }
            do {
                for try await _ in observation.values(in: pool) { await self?.recheck() }
            } catch {
                // The tick still reads.
                Self.log.error("agent browser: watching the database failed: \(error.localizedDescription)")
            }
        }
    }

    /// Starts the tick over, so a browser that just opened is not left to the
    /// idle pace.
    private func scheduleTick() {
        guard server != nil else { return }
        ticking?.cancel()
        ticking = Task { [weak self] in
            while let pace = self?.pace {
                do { try await Task.sleep(for: pace) } catch { return }
                // Its own task: a restart of the tick must not cancel a check half way.
                await Task { await self?.recheck() }.value
                if Task.isCancelled { return }
            }
        }
    }

    private var pace: Duration {
        instances.isEmpty && owed.isEmpty && over.isEmpty ? parts.timing.idle : parts.timing.busy
    }

    // MARK: - Commands

    private func events() -> BrowserSocketServer.Events {
        let identity = identity
        return .init(
            refusal: { key, hello in identity.refusal(of: key, cwd: hello.cwd, token: hello.token) },
            received: { [weak self] connection, request in
                // The main queue keeps the order of arrival.
                DispatchQueue.main.async { MainActor.assumeIsolated { self?.received(request, from: connection) } }
            },
            closed: { [weak self] connection in
                DispatchQueue.main.async { MainActor.assumeIsolated { self?.clientLeft(connection) } }
            }
        )
    }

    private func received(_ request: BrowserWire.Request, from connection: BrowserSocketServer.Connection) {
        guard server != nil, let key = connection.key, !connection.isGone else { return }
        let call = UUID()
        calls[connection.id, default: [:]][call] = Task {
            let response = await answer(request, for: key)
            connection.send(response)
            calls[connection.id]?[call] = nil
        }
    }

    private func clientLeft(_ connection: BrowserSocketServer.Connection) {
        calls.removeValue(forKey: connection.id)?.values.forEach { $0.cancel() }
    }

    private func answer(_ request: BrowserWire.Request, for key: BrowserKey) async -> BrowserWire.Response {
        guard let run = key.connectRun else { return await perform(request, for: key) }
        // The hello was checked when the connection opened, which may be long ago.
        guard connectRuns.isLive(run) else { return .failure(request.id, Self.notLive(key)) }
        if [BrowserWire.Command.eval, BrowserWire.Command.screenshot].contains(request.cmd) {
            // As the Go client says it, for a helper that is not that client.
            return .failure(request.id, .init(.badArgs, "this connection's browser has no \(request.cmd)"))
        }
        let instance = instances[key], cuts = instance?.cuts
        if instance?.isSealed == true { return .failure(request.id, BrowserInstance.sealed) }
        let response = await perform(request, for: key)
        // What it found meanwhile is not for the agent.
        if let instance, instance.closed == nil, instance.cuts != cuts, let why = instance.cutReason {
            return .failure(request.id, why)
        }
        return response.error == nil && !connectRuns.isLive(run) ? .failure(request.id, Self.notLive(key)) : response
    }

    private static func notLive(_ key: BrowserKey) -> BrowserWire.Failure { .init(.unknownKey, "\(key.wire) is not live") }

    private func perform(_ request: BrowserWire.Request, for key: BrowserKey) async -> BrowserWire.Response {
        do {
            switch request.cmd {
            case BrowserWire.Command.ensure:
                return .success(request.id, .object(["instance_id": .string(try await ensure(key).id.uuidString)]))
            case BrowserWire.Command.status:
                return .success(request.id, instances[key].map(status) ?? .object([:]))
            case BrowserWire.Command.installGrant:
                return .success(request.id, try await installGrant(request, on: try open(key)))
            default:
                let instance = try open(key)
                return await (parts.handler ?? commands).handle(request, on: instance)
            }
        } catch {
            return .failure(request.id, Self.failure(error))
        }
    }

    /// What a command that threw answers.
    static func failure(_ error: Error) -> BrowserWire.Failure {
        switch error {
        case let failure as BrowserWire.Failure: failure
        case is CancellationError: .init(.closed, "the call was cancelled")
        default: .init(.failed, error.localizedDescription)
        }
    }

    private func open(_ key: BrowserKey) throws -> BrowserInstance {
        guard let instance = instances[key] else {
            throw BrowserWire.Failure(.noGrant, "the browser is not open; call browser_request first")
        }
        return instance
    }

    /// The key's browser, created when there is none. The hello was checked when
    /// the connection opened, which may be long ago, so the key is checked again.
    private func ensure(_ key: BrowserKey) async throws -> BrowserInstance {
        if key.connectRun == nil {
            let identity = identity
            let standing = try await store.pool.read { db in try identity.standing(of: key, db) }
            if let refusal = BrowserIdentity.refusal(standing, key) { throw refusal }
        }
        guard server != nil else { throw BrowserWire.Failure(.closed, "Watchtower is quitting") }
        try Task.checkCancellation()
        if let instance = instances[key] { return instance }
        let instance = BrowserInstance(key: key, clock: clock, wheelClock: parts.wheelClock, makeDataStore: parts.makeDataStore)
        instance.boundary = parts.makeBoundary?(instance) ?? BrowserBoundary(instance: instance)
        instance.placement = parts.placement
        let id = instance.id
        instance.onCrashedAgain = { [weak self] in self?.crashed(key, id) }
        instance.wheel.onRetiredReturn = { [weak self] in
            self?.closeAndReport(key, .init(.closed, "the owner is done with the browser"))
        }
        if let run = key.connectRun {
            instance.agentName = connectRuns.agent(of: run)
            if connectRuns.isSealed(run) { instance.seal() }
        }
        instances[key] = instance
        changed()
        scheduleTick()
        return instance
    }

    private func crashed(_ key: BrowserKey, _ id: UUID) {
        guard instances[key]?.id == id else { return }
        closeAndReport(
            key, .init(.crashed, "the page crashed twice in a minute and the browser was closed; call browser_request again")
        )
    }

    private func status(_ instance: BrowserInstance) -> BrowserWire.JSON {
        var fields: [String: BrowserWire.JSON] = [
            "instance_id": .string(instance.id.uuidString),
            "title": .string(instance.webView.title ?? ""),
            "url": .string(instance.webView.url?.absoluteString ?? "")
        ]
        if let grant = instance.grant {
            fields["grant_id"] = .int(grant.id)
            fields["domains"] = .array(grant.domains.map { .string($0) })
        }
        return .object(fields)
    }

    // MARK: - install_grant

    private struct InstallArguments: Decodable {
        let grantID: Int64
        let cookies: [BrowserCookie]?

        enum CodingKeys: String, CodingKey {
            case grantID = "grant_id"
            case cookies
        }
    }

    /// Puts an answered grant into force. The domains come from the database;
    /// anything the caller says about them is ignored.
    ///
    /// The highest grant id is the owner's newest decision, whatever the order of
    /// arrival: a lower one is refused, and once a grant is in force every older
    /// row of the browser ends. When a step fails all stays as it was. The grant
    /// already in force is only confirmed.
    private func installGrant(_ request: BrowserWire.Request, on instance: BrowserInstance) async throws -> BrowserWire.JSON {
        let arguments: InstallArguments
        do {
            arguments = try request.args.decoded(as: InstallArguments.self)
        } catch {
            throw BrowserWire.Failure(.badArgs, "install_grant takes grant_id and cookies")
        }
        let store = store, folders = folders, cuts = instance.cuts
        return try await instance.enqueue {
            let id = arguments.grantID, owner = instance.id.uuidString
            // Only calls of this queue change the grant, so this holds to the end. It
            // needs no row: an older grant may or may not be ended yet.
            let current = instance.grant?.id
            if let current, id < current {
                throw BrowserWire.Failure(.noGrant, "grant \(id) was replaced by the newer grant \(current)")
            }
            let domains = try await Task.detached { try store.liveDomains(grantID: id, instanceID: owner) }.value
            guard let domains, !domains.isEmpty else {
                throw BrowserWire.Failure(.noGrant, "grant \(id) is not a live, answered grant of this browser")
            }
            let grant = LiveGrant(id: id, domains: domains, folder: folders.path(id))
            if let closed = instance.closed { throw closed }
            try instance.checkCut(cuts)
            // The CLI may write into it after every answer.
            try folders.create(id)
            if id == current { return .object([:]) }
            // All that waits or fails happens to a new view, aside; the page in force
            // goes on meanwhile. Then the new view takes its place in one step.
            let view = instance.makeView()
            let putInForce: @MainActor () -> Void
            do {
                guard let boundary = instance.boundary else { throw BrowserWire.Failure(.failed, "the browser has no boundary") }
                putInForce = try await boundary.prepare(grant, for: view)
                await self.installCookies(arguments.cookies ?? [], of: grant, in: view.configuration.websiteDataStore)
                if let closed = instance.closed { throw closed }
                try instance.checkCut(cuts)
            } catch {
                Self.remove(id, folders)
                throw error
            }
            putInForce()
            instance.install(grant, in: view)
            self.owed[owner] = id
            if let current { self.over.insert(current) }
            Task { await self.settle() }
            self.changed()
            return .object([:])
        }
    }

    /// Puts the cookies of the granted hosts into the empty jar of a new view, those of
    /// a parent domain that the hosts get as well included. The newer grant decides the
    /// logins: none of an earlier one is there, not even on a host both cover.
    private func installCookies(_ cookies: [BrowserCookie], of grant: LiveGrant, in data: WKWebsiteDataStore) async {
        let jar = data.httpCookieStore
        var invalid = 0
        for cookie in cookies where BrowserDomain.takesCookie(cookie.domain, in: grant.domains) {
            if let cookie = cookie.http { await jar.setCookie(cookie) } else { invalid += 1 }
        }
        if invalid > 0 { parts.onInvalidCookies(invalid) }
    }

    nonisolated private static var log: BrowserLog { BrowserSocketServer.log }
}

/// A cookie as the CLI sends it (Playwright's storage state).
struct BrowserCookie: Codable, Equatable, Sendable {
    let name: String
    let value: String
    let domain: String
    let path: String
    /// Seconds since 1970; negative for a cookie of the browser's session.
    let expires: Double
    let httpOnly: Bool
    let secure: Bool
    let sameSite: String

    /// A cookie domain's host: without the dot that means "and subdomains".
    static func host(_ domain: String) -> String {
        domain.hasPrefix(".") ? String(domain.dropFirst()) : domain
    }

    init(
        name: String, value: String, domain: String, path: String, expires: Double, httpOnly: Bool, secure: Bool, sameSite: String
    ) {
        (self.name, self.value, self.domain, self.path) = (name, value, domain, path)
        (self.expires, self.httpOnly, self.secure, self.sameSite) = (expires, httpOnly, secure, sameSite)
    }

    /// A cookie of the browser's jar, the other way round.
    init(_ cookie: HTTPCookie) {
        let sameSite = switch cookie.sameSitePolicy {
        case .some(.sameSiteStrict): "Strict"
        case .some(.sameSiteLax): "Lax"
        default: "None"
        }
        self.init(
            name: cookie.name, value: cookie.value, domain: cookie.domain, path: cookie.path,
            expires: cookie.isSessionOnly ? -1 : cookie.expiresDate?.timeIntervalSince1970 ?? -1,
            httpOnly: cookie.isHTTPOnly, secure: cookie.isSecure, sameSite: sameSite
        )
    }

    var http: HTTPCookie? {
        var fields: [HTTPCookiePropertyKey: Any] = [
            .name: name, .value: value, .domain: domain, .path: path.isEmpty ? "/" : path
        ]
        if expires >= 0 { fields[.expires] = Date(timeIntervalSince1970: expires) }
        if secure { fields[.secure] = "TRUE" }
        if httpOnly { fields[HTTPCookiePropertyKey("HttpOnly")] = "TRUE" }
        switch sameSite.lowercased() {
        case "strict": fields[.sameSitePolicy] = HTTPCookieStringPolicy.sameSiteStrict
        case "lax": fields[.sameSitePolicy] = HTTPCookieStringPolicy.sameSiteLax
        default: break
        }
        return HTTPCookie(properties: fields)
    }
}
