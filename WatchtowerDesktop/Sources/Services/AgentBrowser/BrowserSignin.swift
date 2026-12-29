import Foundation
import WebKit

/// A sign-in of the owner's: opened by the agent, ended by the owner in the panel.
struct BrowserSignin: Equatable, Sendable {
    enum State: String, Sendable { case open, done, cancelled }

    let host: String
    /// What the owner was asked with: `ask:N` or `action:N`; `connect:N` for a connect
    /// run, whose assistant asks him in its own chat.
    let ref: String
    var state: State = .open
}

extension BrowserInstance {
    /// The owner's Done or Cancel. The state is there before a foreign page
    /// closes, so nobody sees an open sign-in whose page is gone. It ends the
    /// owner's turn as well, also when he never took the wheel.
    func endSignin(_ state: BrowserSignin.State) {
        guard signin?.state == .open else { return }
        signin?.state = state
        if wheel.holder == .owner { wheel.giveBack() } else { ended(.ownersTurnOver) }
    }

    /// The CLI took the result, or nobody will. It takes nothing from an owner who has
    /// the wheel: a foreign page then closes when it goes back.
    func forgetSignin() {
        guard signin != nil else { return }
        signin = nil
        if wheel.holder == .agent { ended(.ownersTurnOver) }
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
        try Self.checkRef(args.ref, of: instance.key)
        guard let host = BrowserDomain.normalized(args.host), grant.covers(host: host), let url = signinAddress(host) else {
            throw Failure(.outsideGrant, "the sign-in is for a host outside what the owner granted")
        }
        if let open = instance.signin { return .fields(["host": .string(open.host), "ref": .string(open.ref)]) }
        try run.check()
        // The one this call came for an answer about was forgotten meanwhile.
        guard instance.wheel.holder == .agent else { throw Self.wheelRefusal(instance) }
        instance.ended(.signinOpened)
        let signin = BrowserSignin(host: host, ref: args.ref)
        let isThere = boundary.shown?.host(percentEncoded: true) == host && boundary.blockedURL == nil
        instance.signin = signin
        let restart: BrowserBoundary.Restart?
        do {
            restart = try await boundary.apply(domains: grant.domains)
            try run.check()
        } catch {
            if instance.signin == signin { instance.forgetSignin() }
            throw error
        }
        // The site may send the browser on to another one, where the owner has his account.
        // A page of the host that ended empty (a form's result, say) gives way to the
        // sign-in address: the form is not sent again.
        if !isThere || restart == .ended { boundary.load(url) }
        return .fields(["host": .string(host), "ref": .string(args.ref)])
    }

    /// A run signs in only in its own browser.
    private static func checkRef(_ ref: String, of key: BrowserKey) throws {
        switch key {
        case .session, .chat:
            guard ref.wholeMatch(of: #/(ask|action):[1-9]\d{0,18}/#) != nil else { throw Failure(.badArgs, "ref is ask:N or action:N") }
        case .connect:
            guard ref == key.wire else { throw Failure(.badArgs, "ref is \(key.wire)") }
        }
    }

    func loginState(_ args: LoginStateArguments, _ run: BrowserRun) async throws -> Answer {
        let instance = run.instance
        if let ref = args.clear, instance.signin?.ref == ref { instance.forgetSignin() }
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
        let own = all.filter { BrowserDomain.takesCookie($0.domain, in: [host]) }
        let list = try own.map { try BrowserWire.decode(BrowserWire.JSON.self, from: JSONEncoder().encode(BrowserCookie($0))) }
        guard try fits(.success(id, .array(list))) else {
            run.instance.forgetSignin()
            throw Failure(.failed, "the cookies of \(host) are too large to save; this sign-in is closed")
        }
        return .bare(.array(list))
    }
}
