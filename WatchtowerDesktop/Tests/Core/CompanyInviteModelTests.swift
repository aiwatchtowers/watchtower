import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The Invite page's model (company connections fixes spec §1, #2184) over
/// a fake CLI: `company share --slug S --json` read once per open, its
/// values passed through untouched, a failure shown as the CLI's line with
/// **Try again**, and the IT profile made by `company profile --slug`.
@MainActor
final class CompanyInviteModelTests: XCTestCase {
    private typealias Model = CompanyInviteModel

    private static let invitation = "Connect Watchtower to Acme:\n"
        + "1. No Watchtower yet? Download it: https://github.com/aiwatchtowers/watchtower/releases/latest\n"
        + "2. Open Watchtower, then open this link: http://127.0.0.1:18551/company/connect?b=eyJ2\n"
        + "3. If the link does not open: in Watchtower, Connections → Connect with a company code, paste:\n"
        + "eyJ2IjoxfQ"

    private static func shareLine(slackAppLink: String = "") throws -> String {
        let object: [String: String] = [
            "slug": "acme", "company": "Acme", "link": "http://127.0.0.1:18551/company/connect?b=eyJ2",
            "code": "eyJ2IjoxfQ", "invitation": invitation, "slack_app_link": slackAppLink
        ]
        let data = try JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])
        return try XCTUnwrap(String(data: data, encoding: .utf8))
    }

    private func model(_ replies: [FakeCLILineStream.Reply]) -> (Model, FakeCLILineStream) {
        let fake = FakeCLILineStream(replies: replies, strict: true)
        fake.onUnscripted = { args in XCTFail("unscripted call: \(args)") }
        return (Model { fake }, fake)
    }

    /// A model no card opened never spins: it says so, and runs nothing.
    func testUnopenedModelFailsVisibly() async {
        let (model, fake) = model([])
        XCTAssertEqual(model.state, .failed(Model.noCompanyLine))
        await model.retry()
        XCTAssertEqual(model.state, .failed(Model.noCompanyLine))
        await model.load(slug: "")
        XCTAssertEqual(model.state, .failed(Model.noCompanyLine))
        XCTAssertTrue(fake.invocations.isEmpty, "no slug: no CLI run")
    }

    /// Opening shows the loading line for that company at once, before the read starts.
    func testPrepareShowsLoadingAtOnce() async throws {
        let (model, fake) = model([.init(lines: [try Self.shareLine()])])
        await model.load(slug: "acme")
        model.prepare(slug: "globex")
        XCTAssertEqual(model.state, .loading, "never the previous company's page")
        XCTAssertEqual(model.slug, "globex")
        XCTAssertEqual(fake.invocations.count, 1, "prepare runs nothing")
    }

    func testLoadReadsTheShareAndPassesValuesThrough() async throws {
        let line = try Self.shareLine(slackAppLink: "slack://app?team=T0ACME&id=A0ACME&tab=about")
        let (model, fake) = model([.init(lines: [line])])
        await model.load(slug: "acme")
        XCTAssertEqual(fake.invocations.map(\.args), [["company", "share", "--slug", "acme", "--json"]])
        guard case .ready(let share) = model.state else { return XCTFail("expected ready, got \(model.state)") }
        XCTAssertEqual(share.slug, "acme")
        XCTAssertEqual(share.company, "Acme")
        XCTAssertEqual(share.link, "http://127.0.0.1:18551/company/connect?b=eyJ2")
        XCTAssertEqual(share.code, "eyJ2IjoxfQ")
        XCTAssertEqual(share.invitation, Self.invitation, "the invitation is Go's text, untouched")
        XCTAssertEqual(share.slackAppLink, "slack://app?team=T0ACME&id=A0ACME&tab=about")
        XCTAssertEqual(model.slug, "acme")
        XCTAssertEqual(model.title, "Invite colleagues to Acme")
        XCTAssertEqual(model.caption, "Send this to colleagues in Slack or by mail. Anyone with it connects "
            + "Acme's apps; it holds no one's sign-in.")
        XCTAssertEqual(model.profileFileName, "Acme-Watchtower.mobileconfig")
    }

    /// `slack_app_link` is "" when this Mac does not know the company's Slack app; absent decodes the same.
    func testEmptySlackAppLink() async throws {
        let (model, _) = model([.init(lines: [try Self.shareLine()])])
        await model.load(slug: "acme")
        guard case .ready(let share) = model.state else { return XCTFail("expected ready") }
        XCTAssertEqual(share.slackAppLink, "")
        let absent = #"{"slug":"acme","company":"Acme","link":"l","code":"c","invitation":"i"}"#
        let old = try JSONDecoder().decode(CompanyShare.self, from: Data(absent.utf8))
        XCTAssertEqual(old.slackAppLink, "")
        XCTAssertTrue(old.slackAppLinkOK, "an older CLI without the envelope: nothing failed")
        XCTAssertEqual(old.slackAppLinkError, "")
        XCTAssertTrue(share.slackAppLinkOK)
        XCTAssertNil(model.slackLinkNote, "an unknown app is not a failure")
    }

    /// `slack_app_link_ok` false: the lookup failed, and the page says why the link is missing.
    func testFailedSlackAppLookupIsShown() async throws {
        let line = #"{"slug":"acme","company":"Acme","link":"l","code":"c","invitation":"i","slack_app_link":"","#
            + #""slack_app_link_ok":false,"slack_app_link_error":"database is locked"}"#
        let (model, _) = model([.init(lines: [line])])
        await model.load(slug: "acme")
        guard case .ready(let share) = model.state else { return XCTFail("expected ready") }
        XCTAssertFalse(share.slackAppLinkOK)
        XCTAssertEqual(share.slackAppLinkError, "database is locked")
        XCTAssertEqual(model.slackLinkNote, "The invitation has no link to the Slack app's About page — Watchtower "
            + "could not read its Slack app: database is locked. The connect link and code work without it.")
    }

    /// No such slug: the CLI's stderr line, then **Try again** reads again.
    func testFailureShowsTheCLILineAndRetryReadsAgain() async throws {
        let (model, fake) = model([
            .init(lines: [], exitCode: 1, stderr: "no company \"acme\"\n"),
            .init(lines: [try Self.shareLine()])
        ])
        await model.load(slug: "acme")
        XCTAssertEqual(model.state, .failed("no company \"acme\""))
        XCTAssertEqual(model.title, "Invite colleagues", "no company name before a read")
        await model.retry()
        guard case .ready = model.state else { return XCTFail("Try again must read again") }
        XCTAssertEqual(fake.invocations.map(\.args), [["company", "share", "--slug", "acme", "--json"],
                                                      ["company", "share", "--slug", "acme", "--json"]])
    }

    func testUnreadableAnswerFails() async {
        let (model, _) = model([.init(lines: ["not json"])])
        await model.load(slug: "acme")
        XCTAssertEqual(model.state, .failed(Model.noAnswer))
    }

    func testNoBinaryFails() async {
        let model = Model { nil }
        await model.load(slug: "acme")
        guard case .failed(let line) = model.state else { return XCTFail("a missing CLI is a failure, not a hang") }
        XCTAssertFalse(line.isEmpty)
    }

    /// Opening another company (or the same one again) reads again: the page shows what it read at open.
    func testLoadingAnotherSlugReadsIt() async throws {
        let other = try Self.shareLine().replacingOccurrences(of: #""slug":"acme""#, with: #""slug":"globex""#)
        let (model, fake) = model([.init(lines: [try Self.shareLine()]), .init(lines: [other])])
        await model.load(slug: "acme")
        await model.load(slug: "globex")
        XCTAssertEqual(fake.invocations.map(\.args).last, ["company", "share", "--slug", "globex", "--json"])
        XCTAssertEqual(model.slug, "globex")
        guard case .ready(let share) = model.state else { return XCTFail("expected ready") }
        XCTAssertEqual(share.slug, "globex")
    }

    /// An older read that lands after a newer one started never overwrites it.
    func testOlderReadNeverOverwritesANewerOne() async throws {
        let fake = FakeCLILineStream()
        let model = Model { fake }
        let first = Task { await model.load(slug: "acme") }
        let held = await fake.session(number: 1)
        fake.enqueue(.init(lines: [], exitCode: 1, stderr: "no company \"globex\""))
        await model.load(slug: "globex")
        held.emit(try Self.shareLine())
        held.exit(code: 0)
        await first.value
        XCTAssertEqual(model.slug, "globex")
        XCTAssertEqual(model.state, .failed("no company \"globex\""))
    }

    /// **Save…**: `company profile --slug` makes the file, as Publish does.
    func testProfileRunsCompanyProfile() async throws {
        let (model, fake) = model([
            .init(lines: [try Self.shareLine()]),
            .init(lines: ["<?xml version=\"1.0\"?>", "<plist/>"])
        ])
        await model.load(slug: "acme")
        let data = await model.profile()
        XCTAssertEqual(fake.invocations.map(\.args).last, ["company", "profile", "--slug", "acme"])
        XCTAssertEqual(data.flatMap { String(data: $0, encoding: .utf8) }, "<?xml version=\"1.0\"?>\n<plist/>\n")
    }

    func testProfileFailureIsNil() async throws {
        let (model, _) = model([.init(lines: [try Self.shareLine()]), .init(lines: [], exitCode: 1, stderr: "boom")])
        await model.load(slug: "acme")
        let data = await model.profile()
        XCTAssertNil(data)
    }

    /// Before a read landed there is no profile to make.
    func testProfileBeforeReadyRunsNothing() async {
        let (model, fake) = model([])
        let data = await model.profile()
        XCTAssertNil(data)
        XCTAssertTrue(fake.invocations.isEmpty)
    }

    /// `company publish --json`'s result carries the same invitation (absent on an older CLI).
    func testPublishResultDecodesInvitation() throws {
        let with = #"{"result":"ok","slug":"acme","link":"l","code":"c","invitation":"Connect Watchtower to Acme:"}"#
        XCTAssertEqual(try JSONDecoder().decode(CompanyPublishResult.self, from: Data(with.utf8)).invitation,
                       "Connect Watchtower to Acme:")
        let without = #"{"result":"ok","slug":"acme","link":"l","code":"c"}"#
        XCTAssertEqual(try JSONDecoder().decode(CompanyPublishResult.self, from: Data(without.utf8)).invitation, "")
    }
}
