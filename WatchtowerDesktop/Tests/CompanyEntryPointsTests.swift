import GRDB
import SwiftUI
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The ways into the company setup the screens spec lists (§2.1) beyond the
/// Companies zone — the Connect… menu's last entries and Jira's empty state
/// — and Email's **Connect Gmail**, which goes where Gmail can connect now
/// that the shared Google app asks for Calendar only (#1887 D11).
@MainActor
final class CompanyEntryPointsTests: XCTestCase {
    private typealias Pres = CompanyConnectionsPresentation

    private static let acmeWithGoogle = #"{"companies":[{"slug":"acme","company":"Acme","forced":false,"personal":false,"#
        + #""vendors":{"google":{"client_id":"goo-1"}}}],"errors":[],"draft":{"state":"none"}}"#
    private static let none = #"{"companies":[],"errors":[],"draft":{"state":"none"}}"#
    private static let damagedDraft = #"{"companies":[],"errors":[{"file":"draft.json","error":"bad json"}],"#
        + #""draft":{"state":"none"}}"#
    private static let damaged = #"{"companies":[],"errors":[{"file":"acme.json","error":"bad json"}],"#
        + #""draft":{"state":"none"}}"#

    // MARK: Connect… menu

    func testConnectMenuEndsWithTheCompanyEntries() throws {
        var pressed: [CompaniesZoneState.Action] = []
        let view = ConnectionsOverviewContent(
            summaries: [ConnectionSummary(service: .slack, accounts: [], blocked: false)],
            companies: EmptyView(),
            onCompanyAction: { pressed.append($0) },
            onOpen: { _ in }
        )
        let menu = try view.inspect().find(ViewType.Menu.self)
        XCTAssertNoThrow(try menu.find(button: "Slack"))
        try menu.find(button: "Set up for my company").tap()
        try menu.find(button: "Connect with a company code").tap()
        XCTAssertEqual(pressed, [.setUpForCompany, .connectWithCode])
    }

    /// Without the company actions (a caller that has no zone) the menu lists services only.
    func testConnectMenuWithoutCompanyActions() throws {
        let view = ConnectionsOverviewContent(summaries: [ConnectionSummary(service: .slack, accounts: [], blocked: false)]) { _ in }
        let menu = try view.inspect().find(ViewType.Menu.self)
        XCTAssertNoThrow(try menu.find(button: "Slack"))
        XCTAssertThrowsError(try menu.find(button: "Set up for my company"))
    }

    /// **Set up for my company** opens the wizard page; **Connect with a
    /// company code** opens the zone's field on the overview — the same
    /// paths the zone's own buttons take.
    func testConnectMenuEntriesRoute() {
        let (appState, _) = LinearConnectionDetailTests.wired()
        appState.performConnectMenuCompanyAction(.setUpForCompany)
        XCTAssertEqual(appState.selectedDestination, .connections)
        XCTAssertEqual(appState.selectedConnection, .companySetup)

        appState.performConnectMenuCompanyAction(.connectWithCode)
        XCTAssertNil(appState.selectedConnection, "the overview, where the field is")
        XCTAssertTrue(appState.companiesZone.codeFieldOpen)
    }

    // MARK: Invite colleagues (#2184)

    /// A card's **Invite colleagues** opens the company's Invite page in the
    /// Connections detail area and reads that company's invitation.
    func testInviteOpensTheInvitePage() async {
        let (appState, _) = LinearConnectionDetailTests.wired()
        let fake = FakeCLILineStream(replies: [.init(lines: [], exitCode: 1, stderr: "no company \"acme\"")])
        appState.companyInvite = CompanyInviteModel { fake }
        appState.companiesZoneActions.invite("acme")
        XCTAssertEqual(appState.companyInvite.state, .loading, "the loading line at once")
        XCTAssertEqual(appState.companyInvite.slug, "acme")
        XCTAssertEqual(appState.selectedDestination, .connections)
        XCTAssertEqual(appState.selectedConnection, .companyInvite)
        await fake.signal.until { !fake.invocations.isEmpty }
        XCTAssertEqual(fake.invocations.map(\.args), [["company", "share", "--slug", "acme", "--json"]])
        XCTAssertFalse(appState.connectionSummaries.contains { $0.service == .companyInvite }, "a page: no card, no badge")
    }

    /// Invite only reads, so a running connect flow leaves it enabled.
    func testCardInviteStaysEnabledWhileAFlowRuns() throws {
        var invited: [String] = []
        let acme = CompanyRef(slug: "acme", name: "Acme", vendors: [.linear: ""])
        let state = Pres.zone(companies: [acme], errors: [], draft: nil, accounts: [], portBusy: false, loading: false)
        var actions = CompaniesZoneActions()
        actions.invite = { invited.append($0) }
        let zone = CompaniesZone(state: state, model: CompaniesZoneModel { nil }, flowBusy: true, actions: actions)
        XCTAssertTrue(try zone.inspect().find(button: CompanyCard.Action.connectRest.title).isDisabled())
        let invite = try zone.inspect().find(button: CompanyCard.Action.invite.title)
        XCTAssertFalse(try invite.isDisabled())
        try invite.tap()
        XCTAssertEqual(invited, ["acme"])
    }

    /// The page: a failed read shows the CLI's line and **Try again** reads
    /// again; a ready one shows the invitation and its values.
    func testInvitePageStates() async throws {
        let fake = FakeCLILineStream(replies: [.init(lines: [], exitCode: 1, stderr: "no company \"acme\"")])
        let model = CompanyInviteModel { fake }
        await model.load(slug: "acme")
        let failed = CompanyInvitePage(model: model)
        XCTAssertNoThrow(try failed.inspect().find(text: "no company \"acme\""))
        fake.enqueue(.init(lines: [#"{"slug":"acme","company":"Acme","link":"http://127.0.0.1:18551/c","code":"eyJ2","#
            + #""invitation":"Connect Watchtower to Acme:","slack_app_link":""}"#]))
        try failed.inspect().find(button: CompanySetupWizardModel.tryAgainTitle).tap()
        await fake.signal.until { fake.invocations.count == 2 }

        let ready = CompanyInvitePage(model: .preview(.ready(CompanyShare(
            slug: "acme", company: "Acme", link: "http://127.0.0.1:18551/c", code: "eyJ2",
            invitation: "Connect Watchtower to Acme:"))))
        XCTAssertNoThrow(try ready.inspect().find(text: "Invite colleagues to Acme"))
        XCTAssertNoThrow(try ready.inspect().find(text: "Connect Watchtower to Acme:"))
        XCTAssertNoThrow(try ready.inspect().find(button: CompanyInviteModel.copyInvitation))
        XCTAssertNoThrow(try ready.inspect().find(text: "http://127.0.0.1:18551/c"))
        XCTAssertNoThrow(try ready.inspect().find(text: "eyJ2"))
        XCTAssertNoThrow(try ready.inspect().find(text: "Acme-Watchtower.mobileconfig"))
    }

    /// A page no card opened says so, with no Try again that could only fail again.
    func testUnopenedInvitePageSaysSo() throws {
        let page = CompanyInvitePage(model: CompanyInviteModel { nil })
        XCTAssertNoThrow(try page.inspect().find(text: CompanyInviteModel.noCompanyLine))
        XCTAssertThrowsError(try page.inspect().find(button: CompanySetupWizardModel.tryAgainTitle))
    }

    // MARK: Jira empty state

    func testJiraEmptyStateOpensTheWizard() async throws {
        let (appState, _) = LinearConnectionDetailTests.wired()
        let (pool, path) = try TestDatabase.createPool()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let vm = JiraAccountsViewModel(dbPool: pool, daemon: FakeDaemonRestarter()) { nil }
        appState.jiraAccountsViewModel = vm
        await vm.refreshAsync()

        let view = JiraConnectionDetail().environment(appState)
        XCTAssertNoThrow(try view.inspect().find(text: Pres.jiraEmpty))
        try view.inspect().find(button: CompaniesZoneState.Action.setUpForCompany.title).tap()
        XCTAssertEqual(appState.selectedConnection, .companySetup)
    }

    // MARK: Connect Gmail

    /// No company has a Google app: the own Google project page in the Google detail.
    func testConnectGmailOpensTheOwnProjectPage() async {
        let (appState, fake) = LinearConnectionDetailTests.wired()
        fake.enqueue(.init(lines: [Self.none]))

        await appState.connectGmail()
        XCTAssertEqual(appState.selectedDestination, .connections)
        XCTAssertEqual(appState.selectedConnection, .google)
        XCTAssertTrue(appState.ownGoogleProject.isOpen)
    }

    /// A stored company with a Google app: the Google detail, where its row's
    /// Connect is the way; no own project page over it. The companies are
    /// read afresh: a company stored since the zone's last read counts.
    func testConnectGmailWithACompanyGoogleAppOpensTheDetail() async {
        let (appState, fake) = LinearConnectionDetailTests.wired()
        fake.enqueue(.init(lines: [Self.none]))
        await appState.companiesZone.reload()
        fake.enqueue(.init(lines: [Self.acmeWithGoogle]))

        await appState.connectGmail()
        XCTAssertEqual(appState.selectedConnection, .google)
        XCTAssertFalse(appState.ownGoogleProject.isOpen)
    }

    /// Failure paths: `company list` failing, or a damaged company file —
    /// whether a company has a Google app is unknown, so the detail (which
    /// shows the read state) opens, never the own page. A damaged setup
    /// draft holds no Google app and does not count.
    func testConnectGmailWithUnknownCompaniesOpensTheDetail() async {
        let (failed, failedFake) = LinearConnectionDetailTests.wired()
        failedFake.enqueue(.init(lines: [], exitCode: 1))
        await failed.connectGmail()
        XCTAssertNotNil(failed.companiesZone.listError)
        XCTAssertEqual(failed.selectedConnection, .google)
        XCTAssertFalse(failed.ownGoogleProject.isOpen)

        let (broken, brokenFake) = LinearConnectionDetailTests.wired()
        brokenFake.enqueue(.init(lines: [Self.damaged]))
        await broken.connectGmail()
        XCTAssertEqual(broken.selectedConnection, .google)
        XCTAssertFalse(broken.ownGoogleProject.isOpen)

        let (draft, draftFake) = LinearConnectionDetailTests.wired()
        draftFake.enqueue(.init(lines: [Self.damagedDraft]))
        await draft.connectGmail()
        XCTAssertTrue(draft.ownGoogleProject.isOpen)
    }

    /// Connect Gmail's read superseded by a newer one (the overview's or an
    /// account refresh's): its own answer never lands, so the route does not
    /// trust whichever snapshot is there — the detail, never the own page.
    func testConnectGmailWhoseReadIsSupersededOpensTheDetail() async {
        let (appState, fake) = LinearConnectionDetailTests.wired()
        let gmail = Task { await appState.connectGmail() }
        let held = await fake.session(number: 1) // Connect Gmail's own `company list`, still open
        fake.enqueue(.init(lines: [Self.none]))
        let newerLanded = await appState.companiesZone.reload()
        XCTAssertTrue(newerLanded, "the newer read lands")
        held.emit(Self.acmeWithGoogle)
        held.exit()
        await gmail.value
        XCTAssertEqual(appState.selectedConnection, .google)
        XCTAssertFalse(appState.ownGoogleProject.isOpen)
    }

    /// Own projects locked (§5.4): the detail, whose empty state offers the company code.
    func testConnectGmailUnderTheOwnProjectLockOpensTheDetail() async {
        let (appState, fake) = LinearConnectionDetailTests.wired(policy: ["AllowOwnGoogleProject": false])
        fake.enqueue(.init(lines: [Self.none]))

        await appState.connectGmail()
        XCTAssertEqual(appState.selectedConnection, .google)
        XCTAssertFalse(appState.ownGoogleProject.isOpen)
    }

    /// The organization blocks Google: the detail with its blocked buttons,
    /// never the own project page (Go would refuse its sign-in at the end).
    func testConnectGmailWithGoogleBlockedOpensTheDetail() async {
        let (appState, fake) = LinearConnectionDetailTests.wired(policy: ["AllowedSources": ["slack", "imap"]])
        fake.enqueue(.init(lines: [Self.none]))

        await appState.connectGmail()
        XCTAssertEqual(appState.selectedConnection, .google)
        XCTAssertFalse(appState.ownGoogleProject.isOpen)
    }

    /// The Email sheet's Gmail card on the (flavorless) test build: the
    /// card says where Gmail connects; Connect Gmail leaves for the Google
    /// detail instead of opening the Calendar-only sheet.
    func testEmailGmailCardRoutesAwayFromTheSharedSheet() async throws {
        let (appState, fake) = LinearConnectionDetailTests.wired()
        fake.enqueue(.init(lines: [Self.none]))
        XCTAssertFalse(appState.sharedGoogleOffersGmail)

        let view = AddEmailAccountView().environment(appState)
        XCTAssertNoThrow(try view.inspect().find(text: Pres.gmailCardLine(offersGmail: false, locks: [])))
        try view.inspect().find(button: Pres.connectGmail).tap()
        await untilObserved { appState.selectedConnection == .google }
        XCTAssertTrue(appState.ownGoogleProject.isOpen)
    }

    /// Purge and reconnect links open a service's accounts page: Jira's
    /// Accounts, Slack's Workspaces (where the connect flow lives), even
    /// when another page was open.
    func testReconnectOpensAccountsPage() {
        let appState = AppState.isolated()
        appState.selectConnectionPage(.boards, of: .jira)
        appState.selectConnectionPage(.reactionCommands, of: .slack)
        appState.openAccountConnection(source: "jira", windows: []) {}
        XCTAssertEqual(appState.selectedConnection, .jira)
        XCTAssertEqual(appState.connectionPages[.jira], .accounts)
        appState.openAccountConnection(source: "slack", windows: []) {}
        XCTAssertEqual(appState.connectionPages[.slack], .workspaces)

        appState.openAccountConnection(source: "google", windows: []) {}
        XCTAssertNil(appState.connectionPages[.google], "a one-page service stores no page")
    }
}
