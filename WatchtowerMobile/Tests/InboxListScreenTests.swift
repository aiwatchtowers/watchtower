import ChatUI
import Foundation
import WatchtowerInterface
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The phone's Inbox list (Inbox redesign plan Task 13, mockup `final.html` §5): the sessions-style groups over
/// `InboxListModel`, the "All ▾" menu, an owner folder as the same list with a fixed filter, the hub's waiting cut
/// line, the thread fold, and the routes the rows push.
@MainActor
final class InboxListScreenTests: XCTestCase {
    typealias Seed = DemoSeed.Inbox

    /// A fixed afternoon, so Today and Earlier never depend on when the test runs.
    private let now: Date = {
        var parts = DateComponents(year: 2026, month: 11, day: 28, hour: 15)
        parts.timeZone = .current
        return Calendar.current.date(from: parts) ?? Date(timeIntervalSince1970: 1_795_000_000)
    }()

    private func list(
        _ feed: Feed,
        _ filter: InboxListFilter = .all,
        expanding: Set<String> = [],
        earlierFolded: Bool = true,
        olderOpen: Bool = false
    ) -> InboxPhoneList {
        InboxPhoneList(
            feed: feed, filter: filter, hidden: InboxHiddenRows(), now: now, expanding: expanding, earlierFolded: earlierFolded,
            olderOpen: olderOpen
        )
    }

    /// The demo feed plus one root card from three days ago (Earlier).
    private func feedWithEarlier() -> Feed {
        var feed = Seed.feed(now: now)
        let old = Seed.card(
            "o950", Seed.rootID, .artifact, "Quarterly planning notes", source: "Planning notes", at: now.addingTimeInterval(-3 * 86_400),
            preview: "Three goals for Q1"
        )
        feed.cards.append(old)
        return feed
    }

    private func rows(_ section: InboxPhoneList.Section) -> [InboxPhoneRow] {
        section.items.compactMap { if case let .row(row) = $0 { row } else { nil } }
    }

    func testRootDrawsGroupsAndFoldedEarlier() throws {
        let folded = list(feedWithEarlier())
        XCTAssertEqual(folded.sections.map(\.title), ["Waiting for you", "Today", "Earlier"])
        XCTAssertEqual(folded.sections.map(\.count), [7, 4, 1], "4 approvals + 3 Waiting for me threads; the root's 4 cards of today")
        XCTAssertEqual(folded.sections.map(\.tone), [.waitingForYou, .secondary, .secondary])

        // P4: approvals, then the reminder, then the rest; a Waiting for me card is one row per waiting thread (P3).
        let waiting = try XCTUnwrap(folded.sections.first)
        XCTAssertEqual(rows(waiting).map(\.id), [
            Seed.slackProposal, Seed.replyProposal, "a103", "r104",
            "\(Seed.waitingForMe)#inbox_item:301", "\(Seed.waitingForMe)#inbox_item:302", "\(Seed.waitingForMe)#inbox_item:303"
        ])
        // The sessions look: dot, title, the coloured status line, the description; a session row's time trailing.
        let approval = try XCTUnwrap(rows(waiting).first)
        XCTAssertEqual(approval.icon, .session(tone: .waitingForYou, isRing: false))
        XCTAssertEqual(approval.title, "Send a Slack message")
        XCTAssertEqual(approval.metaItems, [
            MetaItem(text: InboxText.approveOrReject, tone: .waitingForYou, role: .waiting),
            MetaItem(text: "assistant · 30 min", tone: .secondary, role: .info)
        ])
        XCTAssertNil(approval.time, "an ask row's age is in its meta line")
        // A thread row (mockup §5): Go's row title whole, the message as its description, no time of its own.
        let thread = rows(waiting)[4]
        XCTAssertEqual(thread.title, "Colleague A in #acme-release")
        XCTAssertNil(thread.time)
        // Every waiting row's step is the waiting tone (mockup §5), the model's words kept.
        XCTAssertEqual(thread.metaItems, [
            MetaItem(text: InboxText.replyStep, tone: .waitingForYou, role: .waiting), MetaItem(text: "Slack", tone: .secondary, role: .info)
        ])
        XCTAssertEqual(thread.detail, "Can you sign off the 2.0 checklist before 15:00? QA is done on our side.")
        let reminder = rows(waiting)[3]
        XCTAssertEqual(reminder.metaItems.first, MetaItem(text: InboxText.done, tone: .waitingForYou, role: .waiting))

        let today = folded.sections[1]
        XCTAssertFalse(today.isFoldable)
        let brief = try XCTUnwrap(rows(today).first { $0.id == Seed.brief })
        XCTAssertEqual(brief.icon, .session(tone: .blue, isRing: false), "unread: a filled dot")
        XCTAssertEqual(brief.metaItems, [
            MetaItem(text: InboxText.dailyBrief, tone: .blue, role: .status), MetaItem(text: "10 days", tone: .secondary, role: .info)
        ], "its History's length")
        XCTAssertEqual(brief.time, "08:02")
        XCTAssertEqual(brief.detail, "3 things for today", "the short brief's row (mockup short-brief §7)")
        let tracks = try XCTUnwrap(rows(today).first { $0.id == Seed.tracks })
        XCTAssertEqual(tracks.icon, .session(tone: .secondary, isRing: true), "read: a hollow dot")

        // Earlier is folded with its count shown ("EARLIER 1"); unfolded it lists its row.
        let earlier = folded.sections[2]
        XCTAssertTrue(earlier.isFoldable)
        XCTAssertTrue(earlier.isFolded)
        XCTAssertEqual(earlier.items, [])
        let open = list(feedWithEarlier(), earlierFolded: false).sections[2]
        XCTAssertFalse(open.isFolded)
        XCTAssertEqual(rows(open).map(\.id), ["o950"])
        XCTAssertEqual(InboxPhoneList.earlierFoldedKey, "inbox.earlierFolded")
        // Earlier alone (a folder of old reports) is never folded away: the screen would be empty.
        let reports = list(Seed.reportsFeed(now: now, more: 0), .folder(Seed.reportsID))
        XCTAssertEqual(reports.sections.map(\.title), ["Earlier"])
        XCTAssertEqual(reports.sections.map(\.isFolded), [false])
        XCTAssertEqual(reports.sections.first.map { rows($0).map(\.id) }, [Seed.weeklyReport, "o902"])
        XCTAssertFalse(folded.toneUses.contains { $0.tone == .waitingForYou && !$0.isWaitingOrAsk }, "orange only on waiting rows")
    }

    func testAllMenuNamesFiltersAndFolders() {
        // The seed's Waiting for me card carries its built-in automation, as Go's does (P2).
        let feed = Seed.feed(now: now)
        let menu = InboxFilterMenu(feed: feed, hidden: InboxHiddenRows(), now: now)
        XCTAssertEqual(menu.items.map(\.title), ["All", "Needs approval", "Waiting for me", "Release acme 2.0", "QA", "Blockers", "Team"])
        XCTAssertEqual(menu.items.map(\.filter), [
            .all, .needsApproval, .waitingForMe, .folder(Seed.releaseID), .folder(Seed.qaID), .folder(Seed.blockersID), .folder(Seed.teamID)
        ])
        XCTAssertEqual(menu.items.map(\.number), [7, 4, 3, 2, 0, 1, 0])
        XCTAssertEqual(menu.items.map(\.waits), [true, true, true, false, false, false, false], "amber only for what waits")
        XCTAssertEqual(menu.items.map(\.depth), [0, 0, 0, 0, 1, 0, 0])
        XCTAssertEqual(menu.items.map(\.symbol), ["tray", "checkmark.circle", "quote.bubble", "flag", "testtube.2", "shippingbox", "person.2"])
        XCTAssertEqual(InboxPhoneText.filterMenuLabel("All"), "All ▾")

        // A hidden folder (and what is under it) is not on the menu.
        var hidden = feed
        hidden.folders = hidden.folders.map { folder in
            var folder = folder
            if folder.id == Seed.releaseID { folder.hidden = true }
            return folder
        }
        let hiddenMenu = InboxFilterMenu(feed: hidden, hidden: InboxHiddenRows(), now: now)
        XCTAssertEqual(hiddenMenu.items.map(\.title), ["All", "Needs approval", "Waiting for me", "Blockers", "Team"])
        XCTAssertEqual(hiddenMenu.shown(.folder(Seed.releaseID)), .all, "a chosen folder that went hidden falls back to All")
        XCTAssertEqual(hiddenMenu.shown(.folder(Seed.blockersID)), .folder(Seed.blockersID))
        XCTAssertEqual(InboxFilterPicker.title(menu.items[1]), "Needs approval  4")
        XCTAssertEqual(InboxFilterPicker.title(menu.items[4]), "   QA")
        XCTAssertEqual(InboxFilterPicker.spokenTitle(menu.items[1]), "Needs approval, 4 waiting")
        XCTAssertEqual(InboxFilterPicker.spokenTitle(menu.items[3]), "Release acme 2.0, 2")
        XCTAssertEqual(InboxFilterPicker.spokenTitle(menu.items[4]), "QA")
    }

    /// APPROVAL-01: Needs approval keeps its settled rows (approved, executing), counted 0; its menu entry stays
    /// while the folder holds any, and goes once it holds nothing.
    func testNeedsApprovalStaysWhileItHoldsSettledRows() throws {
        var feed = Seed.feed(now: now)
        var settled = try XCTUnwrap(feed.cards.first { $0.id == Seed.slackProposal })
        settled.approval?.status = "approved"
        settled.waiting = 0
        settled.group = .earlier
        feed.cards = feed.cards.filter { $0.folderID != Seed.approvalsID } + [settled]
        feed.folders = feed.folders.map { folder in
            var folder = folder
            if folder.id == Seed.approvalsID { (folder.count, folder.waiting) = (0, 0) }
            return folder
        }
        let entry = try XCTUnwrap(InboxFilterMenu(feed: feed, hidden: InboxHiddenRows(), now: now).items.first { $0.filter == .needsApproval })
        XCTAssertEqual(entry.number, 0)
        XCTAssertFalse(entry.waits)
        XCTAssertEqual(list(feed, .needsApproval).sections.flatMap { rows($0).map(\.id) }, [Seed.slackProposal])
        feed.cards.removeAll { $0.folderID == Seed.approvalsID }
        XCTAssertFalse(InboxFilterMenu(feed: feed, hidden: InboxHiddenRows(), now: now).items.contains { $0.filter == .needsApproval })
    }

    /// Needs approval stays on the menu while the hub's limit cut every one of its cards (`FolderMore.count`).
    func testNeedsApprovalStaysWhenEveryCardIsCut() throws {
        var feed = Seed.feed(now: now)
        feed.cards.removeAll { $0.folderID == Seed.approvalsID }
        feed.folders = feed.folders.map { folder in
            var folder = folder
            if folder.id == Seed.approvalsID { (folder.count, folder.waiting) = (0, 0) }
            return folder
        }
        feed.more = [FolderMore(folderID: Seed.approvalsID, count: 3, group: "", waiting: 0, waitingOlder: 0)]
        let entry = try XCTUnwrap(InboxFilterMenu(feed: feed, hidden: InboxHiddenRows(), now: now).items.first { $0.filter == .needsApproval })
        XCTAssertEqual(entry.number, 0)
    }

    /// A failed idea verdict offers its named Retry in the row screen's bar; a verdict on its way is off, not gone.
    func testIdeaVerdictRetryAndBusyInTheRowScreen() throws {
        let feed = Seed.feed(now: now)
        let ideas = try XCTUnwrap(feed.cards.first { $0.id == Seed.ideas })
        let model = InboxCardModel(card: ideas, platform: .phone, grants: .all, blocksReadable: true, now: now)
        let approve = ActRequest(
            requestID: "r1", target: Seed.ideas, verb: .ref, params: ActParams(refKind: .idea, refID: 601, refVerb: .approve)
        )
        func state(_ row: InboxRowState) -> PhoneRefRowActions {
            let center = InboxCenter.detached()
            center.showForTour(feed: feed, rows: ["idea:601": row])
            return InboxRefRowActions(center: center, card: model, now: now, onReply: { _ in }, openURL: { _ in })(
                ArtifactRef(kind: .idea, id: 601)
            )
        }
        let refused = state(.refused("The idea changed on the Mac.", .resend(approve, dismiss: nil)))
        XCTAssertEqual(InboxRowDetailView.retryTitle(refused)?.hasPrefix(InboxText.retry), true, "a named Retry")
        let busy = InboxRowDetailView.verdicts(state(.busy(approve)))
        XCTAssertEqual(busy.count, 3, "the verdicts stay drawn")
        XCTAssertTrue(busy.allSatisfy { !$0.enabled }, "and are off while the press is on its way")
    }

    /// All's number is the tab badge: the hub's limit kept 300 of 301 waiting cards, and All still says 301, with
    /// the "1 more waiting" line under the 300 rows.
    func testAllNumberIsTheBadgeWithTheHubsCut() throws {
        let cards = (1...300).map { n in
            Seed.card("o\(n)", Seed.rootID, .artifact, "Card \(n)", source: "Digest", at: now.addingTimeInterval(-Double(n) * 60), waiting: 1)
        }
        let root = Seed.folder(Seed.rootID, .root, "Inbox", parent: nil, position: 0, count: 301, waiting: 301)
        let feed = Feed(
            v: 1, builtAt: "", folders: [root], cards: cards,
            more: [FolderMore(folderID: Seed.rootID, count: 1, group: "", waiting: 1, waitingOlder: 0)]
        )
        let menu = InboxFilterMenu(feed: feed, hidden: InboxHiddenRows(), now: now)
        XCTAssertEqual(menu.items.first?.number, 301)
        XCTAssertEqual(menu.items.first?.number, InboxRootModel(feed: feed, platform: .phone).newBadge, "All = the tab badge")
        let all = list(feed)
        XCTAssertEqual(all.sections.first.map { rows($0).count }, 300)
        XCTAssertEqual(all.waitingMoreLine, "1 more waiting — open on the Mac")
    }

    /// Needs approval names its own cut and its older cards, as the pushed folder did.
    func testNeedsApprovalShowsItsOlderLine() {
        var feed = Seed.feed(now: now)
        feed.more = [FolderMore(folderID: Seed.approvalsID, count: 5, group: "", waiting: 0, waitingOlder: 0)]
        XCTAssertEqual(
            InboxListView.olderLine(feed: feed, filter: .needsApproval, hidden: InboxHiddenRows(), now: now), InboxText.olderCards(5)
        )
        XCTAssertNil(InboxListView.olderLine(feed: feed, filter: .waitingForMe, hidden: InboxHiddenRows(), now: now))
        feed.more = [FolderMore(folderID: Seed.approvalsID, count: 5, group: "", waiting: 2, waitingOlder: 0)]
        XCTAssertEqual(list(feed, .needsApproval).waitingMoreLine, "2 more waiting — open on the Mac")
    }

    /// An approve press that came back unknown keeps the approval's row (it still opens the proposal, whose own
    /// card says Didn't confirm); only a card's own press (Run now) draws Didn't confirm in the row's place.
    func testDecisionPressUnknownKeepsItsRow() throws {
        let center = InboxCenter.detached()
        let feed = Seed.feed(now: now)
        center.showForTour(feed: feed, rows: [Seed.slackProposal: .unknown, Seed.roundup: .unknown])
        let approval = try XCTUnwrap(feed.cards.first { $0.id == Seed.slackProposal })
        XCTAssertFalse(InboxListView.showsUnconfirmed(approval, center.rowState(Seed.slackProposal)))
        XCTAssertEqual(rows(try XCTUnwrap(list(feed).sections.first)).first?.route, .card(Seed.slackProposal), "still opens the proposal")
        let state = InboxApprovalState.make(
            card: approval, rowState: center.rowState(Seed.slackProposal), grants: .all, hubAway: false, hubName: "Acme Mac", now: now
        )
        XCTAssertEqual(state.line, InboxText.didntConfirmPhone, "the opened decision card says Didn't confirm")
        XCTAssertFalse(state.canAnswer)
        let roundup = try XCTUnwrap(feed.cards.first { $0.id == Seed.roundup })
        XCTAssertTrue(InboxListView.showsUnconfirmed(roundup, center.rowState(Seed.roundup)))
    }

    /// A decision's hide resolves through its target: `a77` hidden before any feed was read (a relaunch) still keeps
    /// the recipe's `o812` out of the list and the folder once a feed draws it, and through the next publish.
    func testHiddenTargetHidesTheDrawnCardFedLater() throws {
        var hidden = InboxHiddenRows()
        hidden.hideOnOK("a77")
        var approval = Seed.approval("create_jira_issue", "Create a Jira issue", "Checklist link broken", "args-77")
        approval.actionID = 77
        let recipe = Seed.card(
            "o812", Seed.approvalsID, .artifact, "Create a Jira issue", source: "Needs approval", at: now, waiting: 1,
            refs: [Seed.ref(.action, 77, waits: true)], approval: approval
        )
        var feed = Seed.feed(now: now)
        feed.cards.append(recipe)
        XCTAssertTrue(hidden.isHidden(card: recipe))
        hidden.observe(feed: feed)
        XCTAssertTrue(hidden.isHidden(card: recipe), "a feed still drawing it counts toward the hide, not past it")
        let drawn = InboxPhoneList(
            feed: feed, filter: .all, hidden: hidden, now: now, expanding: [], earlierFolded: false, olderOpen: false
        )
        XCTAssertFalse(drawn.sections.flatMap(\.items).contains { $0.id == "o812" })
        let folder = InboxFolderModel(feed: feed, folderID: Seed.approvalsID, platform: .phone, hidden: hidden, now: now)
        XCTAssertFalse(folder.cards.contains { $0.id == "o812" })
    }

    /// A recipe's artifact carrying a proposal is decided by its decision card: no artifact Done/Dismiss bar
    /// (`closeOutput`), which would close it without deciding.
    func testDecisionCardHasNoArtifactBar() throws {
        let recipe = Seed.card(
            "o812", Seed.approvalsID, .artifact, "Create a Jira issue", source: "Needs approval", at: now, waiting: 1,
            refs: [Seed.ref(.action, 77, waits: true)],
            approval: Seed.approval("create_jira_issue", "Create a Jira issue", "Checklist link broken", "args-77")
        )
        let model = InboxCardModel(card: recipe, platform: .phone, grants: .all, blocksReadable: true, now: now)
        XCTAssertFalse(InboxCardDetailView.showsArtifactBar(recipe, header: InboxCardHeader(model, now: now)))
        let roundup = try XCTUnwrap(Seed.feed(now: now).cards.first { $0.id == Seed.roundup })
        let plain = InboxCardModel(card: roundup, platform: .phone, grants: .all, blocksReadable: true, now: now)
        XCTAssertTrue(InboxCardDetailView.showsArtifactBar(roundup, header: InboxCardHeader(plain, now: now)))
    }

    /// An idea the list reads "Approve, not now or reject" opens its row screen with those verdicts in the bar.
    func testIdeaToJudgeHasItsVerdictsInTheRowScreen() throws {
        let center = InboxCenter.detached()
        let feed = Seed.feed(now: now)
        center.showForTour(feed: feed)
        let ideas = try XCTUnwrap(feed.cards.first { $0.id == Seed.ideas })
        let model = InboxCardModel(card: ideas, platform: .phone, grants: .all, blocksReadable: true, now: now)
        let actions = InboxRefRowActions(center: center, card: model, now: now, onReply: { _ in }, openURL: { _ in })
        let verdicts = InboxRowDetailView.verdicts(actions(ArtifactRef(kind: .idea, id: 601))).map(\.title)
        XCTAssertTrue(verdicts.contains(InboxText.approve), "\(verdicts)")
        XCTAssertTrue(verdicts.contains(InboxText.reject), "\(verdicts)")
        XCTAssertEqual(verdicts.count, 3, "Approve, Not now, Reject")
        let quiet = InboxRowDetailView.verdicts(actions(ArtifactRef(kind: .idea, id: 602)))
        XCTAssertEqual(quiet.count, 0, "an active idea has no verdict to give")
    }

    func testFolderRouteOpensFilteredList() {
        let feed = Seed.feed(now: now)
        let routed = InboxFolderView.list(
            feed: feed, folderID: Seed.releaseID, hidden: InboxHiddenRows(), now: now, expanding: [], earlierFolded: true
        )
        XCTAssertEqual(routed.filter, .folder(Seed.releaseID))
        XCTAssertEqual(routed.title, "Release acme 2.0")
        XCTAssertEqual(routed.sections.map(\.title), ["Today"])
        XCTAssertEqual(routed.sections.first.map { rows($0).map(\.id) }, [Seed.checklist, "o207"])
        XCTAssertEqual(routed, list(feed, .folder(Seed.releaseID)), "the route draws what the menu's folder draws")
        // A folder lists only its own cards: the root's are not there.
        XCTAssertFalse(routed.sections.flatMap { rows($0) }.contains { $0.id == Seed.brief })
        // Needs approval has one look, as on the Mac: its rows, each opening the decision card.
        let approvals = InboxFolderView.list(
            feed: feed, folderID: Seed.approvalsID, hidden: InboxHiddenRows(), now: now, expanding: [], earlierFolded: true
        )
        XCTAssertEqual(approvals.sections.flatMap { rows($0).map(\.route) }, [
            .card(Seed.slackProposal), .card(Seed.replyProposal), .card("a103"), .card("r104")
        ])
        XCTAssertEqual(approvals.sections, list(feed, .needsApproval).sections)
    }

    /// Release acme 2.0 holding one New waiting card and two older than 7 days (Go's `waitingOlder`), the folder
    /// counting 3 waiting, 2 of them older.
    private func olderFeed() -> Feed {
        let root = Seed.folder(Seed.rootID, .root, "Inbox", parent: nil, position: 0, count: 0)
        var release = Seed.folder(Seed.releaseID, .owner, "Release acme 2.0", parent: Seed.rootID, position: 1, count: 3, waiting: 3)
        release.waitingOlder = 2
        let fresh = Seed.card("o1", Seed.releaseID, .artifact, "Fresh", source: "Digest", at: now.addingTimeInterval(-600), waiting: 1)
        let older = [("o2", 9.0), ("o3", 12.0)].map { id, days in
            var card = Seed.card(id, Seed.releaseID, .artifact, "Old \(id)", source: "Digest", at: now.addingTimeInterval(-days * 86_400), waiting: 1)
            card.waitingOlder = 1
            return card
        }
        return Feed(v: 1, builtAt: "", folders: [root, release], cards: [fresh] + older)
    }

    /// Home switches §8 on the phone: under All the older rows fold under "▸ Older than 7 days · M" at the end of
    /// Waiting for you; a tap opens it in place with the rows under it; a folder never folds.
    func testOlderFoldOpensInPlace() throws {
        let closed = try XCTUnwrap(list(olderFeed()).sections.first)
        XCTAssertEqual(closed.count, 3, "the header counts every waiting row, as today")
        XCTAssertEqual(closed.items, [.row(try XCTUnwrap(rows(closed).first)), .olderFold(InboxPhoneList.OlderFold(count: 2, isOpen: false))])
        XCTAssertEqual(rows(closed).map(\.id), ["o1"], "no older row while the fold is closed")
        XCTAssertEqual(InboxPhoneList.OlderFold(count: 2, isOpen: false).label, "▸ Older than 7 days · 2")

        let open = try XCTUnwrap(list(olderFeed(), olderOpen: true).sections.first)
        XCTAssertEqual(open.count, 3)
        XCTAssertEqual(open.items.map(\.id), ["o1", "older-fold", "o2", "o3"])
        XCTAssertEqual(open.items[1], .olderFold(InboxPhoneList.OlderFold(count: 2, isOpen: true)))
        XCTAssertEqual(InboxPhoneList.OlderFold(count: 2, isOpen: true).label, "▾ Older than 7 days · 2")

        // A folder filter keeps every row in place, even asked to open.
        let folder = try XCTUnwrap(list(olderFeed(), .folder(Seed.releaseID), olderOpen: true).sections.first)
        XCTAssertFalse(folder.items.contains { if case .olderFold = $0 { true } else { false } }, "a folder never folds")
        XCTAssertEqual(rows(folder).map(\.id), ["o1", "o2", "o3"])
        let routed = InboxFolderView.list(
            feed: olderFeed(), folderID: Seed.releaseID, hidden: InboxHiddenRows(), now: now, expanding: [], earlierFolded: true
        )
        XCTAssertEqual(routed.sections.first.map { rows($0).map(\.id) }, ["o1", "o2", "o3"], "a pushed folder never folds")
    }

    /// The demo's Older feed (the screenshots' and mockup `state-phone-inbox-older.png`'s) through the hub's records:
    /// badge 7, the seven New rows in place, "▸ Older than 7 days · 234" with the cut part counted.
    func testOlderFoldDemoFeedThroughTheHub() throws {
        let feed = try HubTransport.assemble(try FakeInboxHub.records(Seed.olderFoldFeed(now: now)))
        XCTAssertEqual(InboxRootModel(feed: feed, platform: .phone).newBadge, 7)
        let waiting = try XCTUnwrap(list(feed).sections.first)
        XCTAssertEqual(rows(waiting).count, 7)
        XCTAssertEqual(waiting.items.last, .olderFold(InboxPhoneList.OlderFold(count: 234, isOpen: false)))
        let open = try XCTUnwrap(list(feed, olderOpen: true).sections.first)
        XCTAssertEqual(rows(open).count, 7 + 12, "the cut drafts stay on the Mac")

        // The demo picks it with the launch argument `-demo.inbox older-fold`, else keeps its usual Inbox.
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "InboxListScreenTests.\(UUID().uuidString)"))
        XCTAssertEqual(Seed.launchFeed(now: now, defaults: defaults), Seed.feed(now: now))
        defaults.set("older-fold", forKey: Seed.launchFeedKey)
        XCTAssertEqual(Seed.launchFeed(now: now, defaults: defaults), Seed.olderFoldFeed(now: now))
    }

    /// The All row's number on the menu is the tab badge: New only (D12).
    func testAllRowNumberIsNew() throws {
        let feed = olderFeed()
        let all = try XCTUnwrap(InboxFilterMenu(feed: feed, hidden: InboxHiddenRows(), now: now).items.first)
        let newBadge = InboxRootModel(feed: feed, platform: .phone).newBadge
        XCTAssertEqual(newBadge, 1)
        XCTAssertEqual(all.number, newBadge)
        XCTAssertEqual(all.waits, newBadge > 0)

        var allOlder = feed
        allOlder.folders[1].waitingOlder = 3
        let quiet = try XCTUnwrap(InboxFilterMenu(feed: allOlder, hidden: InboxHiddenRows(), now: now).items.first)
        XCTAssertEqual(quiet.number, 0)
        XCTAssertFalse(quiet.waits, "nothing New waits")
    }

    func testWaitingMoreLine() throws {
        // The hub's 300-card limit cut 290 of the root's cards, 4 of which wait.
        var feed = Seed.feed(now: now)
        feed.more = [FolderMore(folderID: Seed.rootID, count: 290, group: "", waiting: 4, waitingOlder: 0)]
        let assembled = try HubTransport.assemble(try FakeInboxHub.records(feed))
        XCTAssertEqual(assembled.more, [FolderMore(folderID: Seed.rootID, count: 290, group: "", waiting: 4, waitingOlder: 0)])
        XCTAssertEqual(list(assembled).waitingMoreLine, "4 more waiting — open on the Mac")
        XCTAssertEqual(list(assembled, .waitingForMe).waitingMoreLine, "More waiting items not shown — open on the Mac")
        XCTAssertNil(list(assembled, .folder(Seed.releaseID)).waitingMoreLine, "the cut is the root's, not this folder's")
        XCTAssertNil(list(Seed.feed(now: now)).waitingMoreLine, "nothing cut, no line")
    }

    /// One Waiting for me card with `count` waiting threads.
    private func threadsFeed(_ count: Int) -> Feed {
        let refs = (1...count).map { n in
            Seed.ref(
                .inboxItem, Int64(n), waits: true, reply: true, trigger: "mention", title: "Question \(n)", subtitle: "Colleague A · #acme"
            )
        }
        let card = Seed.card(
            "o1", Seed.rootID, .artifact, "Waiting for me", source: "Waiting for me", at: now.addingTimeInterval(-600), waiting: count, refs: refs
        )
        let root = Seed.folder(Seed.rootID, .root, "Inbox", parent: nil, position: 0, count: 1, waiting: count)
        return Feed(v: 1, builtAt: "", folders: [root], cards: [card])
    }

    func testThreadFoldOnThePhone() throws {
        let feed = threadsFeed(8)
        let folded = try XCTUnwrap(list(feed).sections.first)
        XCTAssertEqual(folded.count, 8)
        XCTAssertEqual(folded.items.count, 6, "5 thread rows, then the fold")
        XCTAssertEqual(rows(folded).map(\.title), (1...5).map { "Question \($0)" })
        let fold = InboxPhoneList.Fold(cardID: "o1", count: 3, isFolded: true)
        XCTAssertEqual(folded.items.last, .fold(fold))
        XCTAssertEqual(fold.label, "▸ 3 more threads")

        // Expanded in place: every row, then the fold to close it again; the header count is unchanged.
        let expanded = try XCTUnwrap(list(feed, expanding: ["o1"]).sections.first)
        XCTAssertEqual(expanded.count, 8)
        XCTAssertEqual(rows(expanded).map(\.title), (1...8).map { "Question \($0)" })
        XCTAssertEqual(expanded.items.last, .fold(InboxPhoneList.Fold(cardID: "o1", count: 3, isFolded: false)))
        XCTAssertEqual(InboxPhoneList.Fold(cardID: "o1", count: 3, isFolded: false).label, "▾ 3 more threads")
        XCTAssertEqual(InboxPhoneList.Fold(cardID: "o1", count: 1, isFolded: true).label, "▸ 1 more thread")
        XCTAssertNil(try XCTUnwrap(list(threadsFeed(5)).sections.first).items.first { if case .fold = $0 { true } else { false } })

        // The open folds are remembered per card (`inbox.expandedThreadFolds`); a card that left the feed drops out.
        XCTAssertEqual(InboxThreadFolds.key, "inbox.expandedThreadFolds")
        let opened = InboxThreadFolds.toggled("o1", in: InboxThreadFolds.encode(["gone"]), feedIDs: ["o1"])
        XCTAssertEqual(InboxThreadFolds.decode(opened), ["o1"])
        XCTAssertEqual(InboxThreadFolds.decode(InboxThreadFolds.toggled("o1", in: opened, feedIDs: ["o1"])), [])
        XCTAssertEqual(InboxThreadFolds.expanding(InboxThreadFolds.encode(["o1", "gone"]), feedIDs: ["o1"]), ["o1"])
    }

    func testExplodedRowPushesRowRoute() throws {
        var feed = threadsFeed(1)
        feed.cards[0].refFacts = [
            Seed.ref(.inboxItem, 7, waits: true, reply: true, trigger: "dm", title: "Are we keeping the old page?", subtitle: "Colleague B · DM")
        ]
        feed.cards[0].waiting = 1
        let waiting = try XCTUnwrap(list(feed).sections.first)
        let row = try XCTUnwrap(rows(waiting).first { $0.id == "o1#inbox_item:7" })
        XCTAssertEqual(row.route, .row(cardID: "o1", row: "inbox_item:7"))
        // A card's own row opens the card.
        let today = try XCTUnwrap(list(Seed.feed(now: now)).sections.first { $0.title == "Today" })
        XCTAssertEqual(rows(today).first { $0.id == Seed.brief }?.route, .card(Seed.brief))
    }
}
