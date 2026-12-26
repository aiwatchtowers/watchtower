import Foundation
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// Sign In on the Host for a Quick Connection and a Google account (UI spec
/// §2.4, §2.5) over `aoh signin … --json --stream`.
@MainActor
final class AlwaysOnHostQuickConnectionSigninTests: XCTestCase {
    typealias Model = AlwaysOnHostModel

    private var cli: ScriptedHubCLI!
    private var streamer: FakeAOHStreamer!
    private var clock = AOHFixture.now

    private func loaded(connection: String = "none") async -> Model {
        cli = ScriptedHubCLI()
        streamer = FakeAOHStreamer()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts(connection: connection))
        let model = Model(cli: cli, streamer: streamer) { [weak self] in self?.clock ?? AOHFixture.now }
        await model.load(hubOn: true, iCloud: false)
        return model
    }

    /// Starts the sign-in and waits until its stream is up.
    private func start(_ model: Model, _ kind: Model.Row.Kind) -> Task<Void, Never> {
        Task { await model.signIn(kind) }
    }

    private func streamUp() async {
        await untilTurn { !self.streamer.sessions.isEmpty }
    }

    private func notion(_ model: Model) -> Model.Row? {
        model.connectionRows.first { $0.id == .connection(7) }
    }

    func testConnectedShowsSignedInUntilTheHostReportsIt() async {
        let model = await loaded()
        let run = start(model, .connection(7))
        await streamUp()
        XCTAssertEqual(streamer.started, [["aoh", "signin", "--connection", "7", "--json", "--stream"]])
        XCTAssertEqual(model.signingIn, .connection(7))
        XCTAssertTrue(model.busy)
        streamer.last.push(#"{"event":"authorize","url":"https://auth.example.com/a"}"#)
        streamer.last.push(#"{"event":"done","ok":true,"account":"Notion"}"#)
        streamer.last.end()
        await run.value
        XCTAssertNil(model.signingIn)
        XCTAssertEqual(notion(model)?.caption, Model.signedIn)
        XCTAssertNil(notion(model)?.action)
        // Grouped by what the row says: among the host's own, ahead of the host-only ones.
        XCTAssertEqual(model.connectionRows.map(\.title), ["Notion", "Linear"])

        // A read from before the host applied it does not undo the row…
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(notion(model)?.caption, Model.signedIn)
        // …but once the request has expired, the host's own report wins.
        clock = clock.addingTimeInterval(Model.staleAfter + 1)
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts(asOf: Model.staleAfter, connection: "none"))
        await model.load(hubOn: true, iCloud: false)
        XCTAssertEqual(notion(model)?.caption, Model.onThisMacOnly)
    }

    func testRegistrationUnsupportedSaysTheToolsStayOnThisMac() async {
        let model = await loaded()
        let run = start(model, .connection(7))
        await streamUp()
        streamer.last.push(#"{"event":"done","ok":false,"reason":"registration_unsupported"}"#)
        streamer.last.failureText = "aoh signin: registration_unsupported"
        streamer.last.end()
        await run.value
        XCTAssertEqual(notion(model)?.caption, "This server does not let a second host sign in. Its tools work on this Mac only.")
        XCTAssertEqual(notion(model)?.tone, .warning)
        XCTAssertNil(notion(model)?.action, "no Try Again: it would fail the same way")
        XCTAssertEqual(model.connectionRows.map(\.title), ["Linear", "Notion"], "a refusal stays among this Mac's")
    }

    func testExpiredOffersTryAgain() async {
        let model = await loaded()
        let run = start(model, .connection(7))
        await streamUp()
        streamer.last.push(#"{"event":"done","ok":false,"reason":"expired"}"#)
        streamer.last.end()
        await run.value
        XCTAssertEqual(notion(model)?.caption, "The sign-in took too long. Try again.")
        XCTAssertEqual(notion(model)?.tone, .error)
        XCTAssertEqual(notion(model)?.action, Model.tryAgainTitle)

        // Try Again runs it once more.
        let again = start(model, .connection(7))
        await untilTurn { self.streamer.sessions.count == 2 }
        streamer.last.push(#"{"event":"done","ok":true}"#)
        streamer.last.end()
        await again.value
        XCTAssertEqual(notion(model)?.caption, Model.signedIn)
    }

    /// The CLI dies before `done`: its sentence, with Try Again.
    func testStreamEndingWithoutDoneShowsTheFailure() async {
        let model = await loaded()
        let run = start(model, .connection(7))
        await streamUp()
        streamer.last.failureText = "The hub is off."
        streamer.last.end()
        await run.value
        XCTAssertEqual(notion(model)?.caption, "The hub is off.")
        XCTAssertEqual(notion(model)?.action, Model.tryAgainTitle)
    }

    func testCancelStopsTheStreamAndLeavesTheRowAsItWas() async {
        let model = await loaded()
        let run = start(model, .connection(7))
        await streamUp()
        model.cancelSignIn()
        await run.value
        XCTAssertTrue(streamer.last.stopped)
        XCTAssertNil(model.signingIn)
        XCTAssertEqual(notion(model)?.caption, Model.onThisMacOnly)
        XCTAssertEqual(notion(model)?.action, Model.signInTitle)
    }

    /// Cancel before the child is up: the late child stops at once.
    func testCancelWhileStartingStopsTheLateChild() async {
        let model = await loaded()
        streamer.holdsStarts = true
        let run = start(model, .connection(7))
        await untilTurn { self.streamer.started.count == 1 }
        model.cancelSignIn()
        streamer.releaseStarts()
        await run.value
        XCTAssertTrue(streamer.last.stopped)
        XCTAssertNil(model.signingIn)
        XCTAssertEqual(notion(model)?.action, Model.signInTitle)
    }

    /// Cancel and Sign In again on the same row: the old stream's end does
    /// not touch the new one.
    func testOldStreamEndDoesNotTouchTheNewSignIn() async {
        let model = await loaded()
        let first = start(model, .connection(7))
        await streamUp()
        let old = streamer.last
        model.cancelSignIn()
        let second = start(model, .connection(7))
        await untilTurn { self.streamer.sessions.count == 2 }
        old.push(#"{"event":"done","ok":false,"reason":"denied"}"#)
        old.end()
        await first.value
        XCTAssertEqual(model.signingIn, .connection(7), "the new sign-in still waits")
        XCTAssertTrue(model.busy)
        streamer.last.push(#"{"event":"done","ok":true}"#)
        streamer.last.end()
        await second.value
        XCTAssertNil(model.signingIn)
        XCTAssertEqual(notion(model)?.caption, Model.signedIn)
    }

    func testGoogleAccountSignsInByProviderAndID() async {
        let model = await loaded()
        let run = start(model, .account(source: "google", id: 2))
        await streamUp()
        XCTAssertEqual(streamer.started, [["aoh", "signin", "--provider", "google", "--account", "2", "--json", "--stream"]])
        streamer.last.push(#"{"event":"done","ok":false,"reason":"dpop_unsupported"}"#)
        streamer.last.end()
        await run.value
        let row = model.accountRows.first { $0.id == .account(source: "google", id: 2) }
        XCTAssertEqual(row?.caption, "Google did not give the host a sign-in it can keep. Try again later.")
        XCTAssertEqual(row?.action, Model.tryAgainTitle)
    }

    /// One stream at a time: a second sign-in while one waits starts nothing.
    func testOneSignInAtATime() async {
        let model = await loaded()
        let run = start(model, .connection(7))
        await streamUp()
        await model.signIn(.account(source: "google", id: 2))
        XCTAssertEqual(streamer.started.count, 1)
        model.cancelSignIn()
        await run.value
    }

    func testAwayHostStartsNoSignIn() async {
        cli = ScriptedHubCLI()
        streamer = FakeAOHStreamer()
        cli.answer(AlwaysOnHostCLI.statusArgs, AOHFixture.status())
        cli.answer(AlwaysOnHostCLI.accountsArgs, AOHFixture.accounts(asOf: -20 * 60))
        let model = Model(cli: cli, streamer: streamer) { AOHFixture.now }
        await model.load(hubOn: true, iCloud: false)
        await model.signIn(.connection(7))
        XCTAssertTrue(streamer.started.isEmpty)
    }
}
