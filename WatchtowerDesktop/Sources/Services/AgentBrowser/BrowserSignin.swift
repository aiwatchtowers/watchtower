import Foundation
import WebKit

/// A sign-in of the owner's: opened by the agent, ended by the owner in the panel.
struct BrowserSignin: Equatable, Sendable {
    enum State: String, Sendable { case open, done, cancelled }

    let host: String
    /// What the owner was asked with: `ask:N` or `action:N`.
    let ref: String
    var state: State = .open
}

extension BrowserInstance {
    /// The owner's Done or Cancel. The state is there before the sign-in hosts
    /// close, so nobody sees an open sign-in whose pages are gone. It ends the
    /// owner's turn as well.
    func endSignin(_ state: BrowserSignin.State) async throws {
        guard signin?.state == .open else { return }
        signin?.state = state
        defer { wheel.giveBack() }
        try await (boundary as? BrowserBoundary)?.setSigninOpen(false)
    }

    /// The CLI took the result, or nobody will. It takes nothing from an owner who has
    /// the wheel: the hosts then close when it goes back.
    func forgetSignin() async throws {
        guard signin != nil else { return }
        signin = nil
        guard wheel.holder == .agent else { return }
        try await (boundary as? BrowserBoundary)?.setSigninOpen(false)
    }
}

extension BrowserCommands {
    // MARK: - Signing in

    struct LoginArguments: Decodable {
        let host: String
        let ref: String
    }

    struct LoginStateArguments: Decodable { let clear: String? }

    /// The first sign-in stays, whoever asks next; the answer tells which it is.
    func loginOpen(_ args: LoginArguments, _ run: BrowserRun, _ grant: LiveGrant) async throws -> Answer {
        let instance = run.instance, boundary = run.boundary
        guard args.ref.wholeMatch(of: #/(ask|action):[1-9]\d{0,18}/#) != nil else { throw Failure(.badArgs, "ref is ask:N or action:N") }
        guard let host = BrowserDomain.normalized(args.host), grant.covers(host: host), let url = signinAddress(host) else {
            throw Failure(.outsideGrant, "the sign-in is for a host outside what the owner granted")
        }
        if let open = instance.signin { return .fields(["host": .string(open.host), "ref": .string(open.ref)]) }
        try run.check()
        // The one this call came for an answer about was forgotten meanwhile.
        guard instance.wheel.holder == .agent else { throw Self.wheelRefusal(instance) }
        let signin = BrowserSignin(host: host, ref: args.ref)
        let isThere = boundary.shown?.host(percentEncoded: true) == host && boundary.blockedURL == nil
        instance.signin = signin
        do {
            try await boundary.setSigninOpen(true)
            try run.check()
        } catch {
            if instance.signin == signin { try? await instance.forgetSignin() }
            throw error
        }
        // Not the agent's: its page may send the browser on to a host the owner
        // allowed for signing in. To no other, and none is offered.
        if !isThere { boundary.load(url, for: .page) }
        return .fields(["host": .string(host), "ref": .string(args.ref)])
    }

    func loginState(_ args: LoginStateArguments, _ run: BrowserRun) async throws -> Answer {
        let instance = run.instance
        if let ref = args.clear, instance.signin?.ref == ref { try await instance.forgetSignin() }
        guard let signin = instance.signin else {
            return .fields(["state": .string("none"), "host": .string(""), "ref": .string("")])
        }
        return .fields(["state": .string(signin.state.rawValue), "host": .string(signin.host), "ref": .string(signin.ref)])
    }

    // MARK: - cookies

    struct CookieArguments: Decodable { let host: String }

    /// What the browser sends to a host, and to the hosts under it. A login never
    /// goes into a file, which the agent could read: one too large for a line is
    /// refused, and its sign-in is over, for the next would end the same way.
    func cookies(of name: String, _ id: Int64, _ run: BrowserRun, _ grant: LiveGrant) async throws -> Answer {
        guard let host = BrowserDomain.normalized(name), grant.covers(host: host) else {
            throw Failure(.outsideGrant, "the host is outside what the owner granted")
        }
        let jar = run.instance.webView.configuration.websiteDataStore.httpCookieStore
        guard let all: [HTTPCookie] = try await run.wait(nil, { done in jar.getAllCookies { done(.success($0)) } }) else {
            throw BrowserRun.late
        }
        try run.check()
        let own = all.filter { cookie in
            let domain = BrowserCookie.host(cookie.domain).lowercased()
            return BrowserDomain.allowed(domain, in: [host]) || (cookie.domain.hasPrefix(".") && host.hasSuffix("." + domain))
        }
        let list = try own.map { try BrowserWire.decode(BrowserWire.JSON.self, from: JSONEncoder().encode(BrowserCookie($0))) }
        guard try fits(.success(id, .array(list))) else {
            try? await run.instance.forgetSignin()
            throw Failure(.failed, "the cookies of \(host) are too large to save; this sign-in is closed")
        }
        return .bare(.array(list))
    }
}
