import AppKit
import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The Mac Inbox laid out like the Workbench (Inbox redesign #2427, mockup
/// `docs/design/mockups/inbox-redesign/final.html` §1–§3 and §7): the list
/// with a waiting row selected, the brief's Today and History, the
/// "Inbox ⌄" menu, a gone card with the list shown and hidden, and the empty
/// Inbox. Each frame is `ActionStripActionsView` over a view model that
/// read `feed()` through the fake tower at its fixed moment. Sample data
/// only: acme, Colleague A/B.
@MainActor
enum InboxListShotFixtures {
    private static var paths: [String] = []
    private static let defaultsSuite = "InboxListShotFixtures"

    static func cleanUp() {
        InboxNotSetUpShotFixtures.cleanUp()
        paths.forEach(TestDatabase.cleanup(path:))
        paths = []
        UserDefaults().removePersistentDomain(forName: defaultsSuite)
    }

    enum Frame: String, CaseIterable {
        case waitingSelected = "inbox-list-waiting-selected"
        case briefToday = "inbox-brief-today"
        case briefHistory = "inbox-brief-history"
        case switcherMenu = "inbox-switcher-menu"
        case cardGone = "inbox-card-gone"
        case listHidden = "inbox-list-hidden"
        case empty = "inbox-empty"
        /// Tune open in the card pane's place (mockup §4), the waiting row still selected.
        case tune = "inbox-tune"
        /// Three rows older than 7 days folded at the end of Waiting for you
        /// (Home switches §8, `state-inbox-older-folded.png`).
        case olderFolded = "inbox-list-older-folded"
        /// The fold open on its selected row (`state-inbox-older-open.png`).
        case olderOpen = "inbox-list-older-open"
        /// "Folded by your rules · 47", closed at the end of All (quiet
        /// start, screen 3).
        case rulesFolded = "inbox-list-folded"
        /// The same group open with more than the feed carries, one of its
        /// messages in the card pane.
        case rulesFoldedOpen = "inbox-list-folded-open"
        /// "Not set up: …" at the bottom of the list (quiet start, screen 3).
        case notSetUp = "inbox-not-set-up"

        var showsFoldedByRules: Bool { [.rulesFolded, .rulesFoldedOpen, .notSetUp].contains(self) }
    }

    static var shots: [DesignShot] {
        Frame.allCases.map { frame in
            DesignShot(name: frame.rawValue, prepare: { try await view(frame) },
                       size: NSSize(width: 1180, height: 720))
        } + InboxFolderMenuShotFixtures.shots + InboxNotSetUpShotFixtures.shots
    }

    /// The second owner folder the menu lists (mockup §3).
    private static let team = InboxListFeeds.folder(11, title: "Team", position: 2)

    /// The mockup's Inbox: six rows waiting (the create-target approval,
    /// Colleague A's and B's threads, a save, a Confluence edit, a
    /// reminder), three today, nine earlier; Release acme 2.0 holds two
    /// cards. Each folder's count and waiting are its own cards', as Go
    /// counts them.
    static func feed() throws -> Feed {
        var sdk = try InboxListFeeds.approval("a1", title: "Create target “Upgrade SDK to 4.2”")
        sdk.approval?.summary = "Upgrade SDK to 4.2"
        sdk.approval?.reason = sdkReason
        sdk.approval?.external = false
        var threads = try InboxListFeeds.artifact(
            "o7", automation: 1, title: "Waiting for me", unread: true, waiting: 2, group: .waiting, refs: [
                InboxListFeeds.ref(.inboxItem, 1, reply: true) {
                    $0.title = "Colleague A · #release-acme"
                    $0.subtitle = "Can you look at the release review before tonight?"
                    $0.triggerType = "mention"
                },
                InboxListFeeds.ref(.inboxItem, 2, reply: true) {
                    $0.title = "Colleague B · mail"
                    $0.subtitle = "Please confirm the Q1 budget by Monday"
                    $0.triggerType = "email_received"
                }
            ])
        threads.automation = CardAutomation(id: 1, name: "Waiting for me", builtinID: "waiting-for-me", runID: 7)
        var cards = [
            sdk, threads,
            try InboxListFeeds.approval("a3", tool: "save_automation", title: "Save “Weekly mail roundup”"),
            try InboxListFeeds.approval("a10", tool: "edit_confluence_page", title: "Page edit “Runbook acme”"),
            try InboxListFeeds.reminder("r1"),
            try InboxListFeeds.brief(history: 30),
            try InboxListFeeds.legacy("watchman", kind: .watchman, title: "Watchman — night of Nov 15"),
            try InboxListFeeds.legacy("ideas", kind: .ideas, title: "Idea finder")
        ]
        cards += try (1...9).map { try InboxListFeeds.artifact("o\(100 + $0)", title: "Digest \($0)") }
        cards += try [("o201", "status"), ("o202", "blockers")].map { id, topic in
            try InboxListFeeds.artifact(id, folder: InboxListFeeds.release.id, title: "Release acme 2.0 — \(topic)")
        }
        let icons: [Int64: String] = [InboxListFeeds.release.id: "flag", team.id: "person.2"]
        let folders = [InboxListFeeds.root, InboxListFeeds.approvals, InboxListFeeds.release, team].map { folder in
            var counted = folder
            counted.icon = icons[folder.id] ?? ""
            let own = cards.filter { $0.folderID == folder.id }
            counted.count = own.count
            counted.waiting = own.reduce(0) { $0 + $1.waiting }
            return counted
        }
        return InboxListFeeds.feed(folders: folders, cards: cards)
    }

    private static let sdkReason = "SDK 4.1 stops getting patches in January."

    /// Proposals Go flagged older than 7 days, for the Older fold's frames.
    private static func olderCards() throws -> [Card] {
        try [("a21", "Archive acme 1.x"), ("a22", "Rotate the staging keys"), ("a23", "Retire the old runbook")]
            .map { id, text in try InboxListFeeds.olderApproval(id, title: "Create target “\(text)”") }
    }

    /// Clear of the waiting thread rows' own item ids.
    private static let foldedIDBase = 100

    /// `feed` cut to a few cards, so the list's end is on screen, with three
    /// messages the rules fold of `total`.
    private static func foldedByRules(_ feed: Feed, total: Int) throws -> Feed {
        var feed = feed
        var card = try InboxListFeeds.folded(3)
        for index in 0..<3 {
            card.legacy?.items[index].id += Int64(foldedIDBase)
            card.refFacts[index].id += Int64(foldedIDBase)
        }
        feed.cards = feed.cards.filter { ["a1", "o7", "brief-2025-11-16", "o101"].contains($0.id) } + [card]
        feed.folded = total
        feed.setup = FeedSetup(state: "rules", freshStart: "none", freshStartAt: 0, freshStartError: "", waiting: 2)
        return feed
    }

    private static func view(_ frame: Frame) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let defaults = UserDefaults(suiteName: defaultsSuite) ?? .standard
        defaults.removePersistentDomain(forName: defaultsSuite)
        var feed = frame == .empty ? InboxListFeeds.feed(cards: []) : try feed()
        if frame == .olderFolded || frame == .olderOpen { feed.cards += try olderCards() }
        if frame.showsFoldedByRules {
            feed = try foldedByRules(feed, total: frame == .rulesFoldedOpen ? 450 : 47)
            try await pool.write { db in
                try TestDatabase.insertInboxItem(db, snippet: "Build 412 is green, nothing to do.")
                try db.execute(sql: "UPDATE inbox_items SET id = \(foldedIDBase + 1) WHERE id = (SELECT MAX(id) FROM inbox_items)")
            }
        }
        // The create-target approval's record (card a1), so its card body
        // and the row's own buttons draw.
        if frame != .empty {
            _ = try await pool.write { db in
                try TestDatabase.insertAgentAction(
                    db, argsJSON: #"{"text":"Upgrade SDK to 4.2","reason":"\#(sdkReason)"}"#, reason: sdkReason,
                    createdAt: "2025-11-16T11:48:00Z")
            }
        }
        // The selected older row's record (card a21), so its card body and
        // the row's buttons draw as on any other row of the list.
        if frame == .olderOpen {
            try await pool.write { db in
                try TestDatabase.insertAgentAction(
                    db, argsJSON: #"{"text":"Archive acme 1.x","reason":"Nobody has opened 1.x since the 2.0 release."}"#,
                    reason: "Nobody has opened 1.x since the 2.0 release.", createdAt: "2025-11-01T11:48:00Z")
                try db.execute(sql: "UPDATE agent_actions SET id = 21 WHERE id = (SELECT MAX(id) FROM agent_actions)")
            }
        }
        let tower = try FeedCaseTransport.serving(feed, pool: pool)
        // The menu reads the folders' icons off the tree, as the feed has them.
        try await pool.write { db in
            for folder in feed.folders where !folder.icon.isEmpty {
                try db.execute(sql: "UPDATE inbox_folders SET icon = ? WHERE id = ?", arguments: [folder.icon, folder.id])
            }
        }
        // Labeled: the init's last closure is findCLI, not the clock.
        // swiftlint:disable trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: defaults,
                                      clock: { InboxListFeeds.now })
        // swiftlint:enable trailing_closure
        await vm.followWriting(tower)
        switch frame {
        case .rulesFoldedOpen:
            vm.toggleFolded()
            await vm.selectListEntry("legacy:folded#inbox_item:\(foldedIDBase + 1)", byOwner: false)
        case .waitingSelected, .switcherMenu, .tune, .olderFolded, .rulesFolded, .notSetUp:
            await vm.selectListEntry("a1", byOwner: false)
        case .olderOpen:
            // A selected older row opens the fold on itself.
            await vm.selectListEntry("a21", byOwner: false)
        case .briefToday:
            await vm.selectListEntry("brief-2025-11-16", byOwner: false)
        case .briefHistory:
            await vm.selectListEntry("brief-2025-11-16", byOwner: false)
            vm.cardSegment = .history
        case .cardGone, .listHidden:
            // The save was handled on the phone: its card leaves the feed.
            await vm.selectListEntry("a3", byOwner: true)
            vm.listPanelHidden = frame == .listHidden
            var after = feed
            after.cards.removeAll { $0.id == "a3" }
            vm.receiveTowerFeed(after)
            await vm.refresh()
            XCTAssertTrue(vm.selectedCardGone, "the gone state")
        case .empty:
            break
        }
        let tune: InboxTuningChat? = frame == .tune ? try await InboxTuneShotFixtures.chat(pool) : nil
        var inbox = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in }, makeTuneChat: tune.map { chat in { _ in chat } },
            tuneOpen: tune != nil)
        inbox.now = InboxListFeeds.now
        inbox.onOpenAutomation = { _ in }
        let app = frame == .notSetUp ? try await InboxNotSetUpShotFixtures.app() : AppState()
        return AnyView(inbox
            .overlay(alignment: .topLeading) {
                if frame == .switcherMenu {
                    // The menu "Inbox ⌄" opens, under the header (a real
                    // popover does not render in a shot).
                    InboxListSwitcherMenu(vm: vm).shotPopover().padding(.top, 40).padding(.leading, Spacing.regular)
                }
            }
            .environment(app)
            .detailBackground())
    }
}

/// The folder rows of the "Inbox ⌄" menu (`InboxFolderMenu` inside
/// `InboxListSwitcherMenu`) in each of their editing states, drawn from the
/// view model's own `folderMenu`: a test database holds the tree (tests write
/// the folder tables; the Desktop never does), a fake CLI answers the
/// writes, and each state is reached through the model's own presses.
@MainActor
enum InboxFolderMenuShotFixtures {
    /// The folders a shot's database holds, in tree order.
    enum Folder: String, CaseIterable {
        case release, blockers, team, shortRelease, oldSprint
    }

    private static var poolPaths: [String] = []
    private static let defaultsSuite = "InboxFolderMenuShotFixtures"
    /// Writes held open for a shot (a move in progress); cancelled by `cleanUp`.
    private static var heldWrites: [Task<Void, Never>] = []

    static func cleanUp() {
        heldWrites.forEach { $0.cancel() }
        heldWrites = []
        poolPaths.forEach(TestDatabase.cleanup(path:))
        poolPaths = []
        UserDefaults().removePersistentDomain(forName: defaultsSuite)
    }

    static var shots: [DesignShot] {
        let names = ["hidden-shown", "new-folder", "drag", "changed", "cli-unavailable", "write-refused",
                     "move-pending", "delete-confirm"]
        return names.map { state in
            DesignShot(name: "inbox-switcher-menu-\(state)", prepare: {
                let vm = try await reached(state)
                return AnyView(InboxListSwitcherMenu(vm: vm)
                    .shotPopover()
                    .padding(Spacing.regular)
                    .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                    .detailBackground())
            }, size: NSSize(width: 320, height: 460))
        }
    }

    /// A view model over a database with `folders` (ids by slug), its
    /// folder menu read. `runner` nil: no CLI to write with.
    static func model(
        _ folders: [Folder],
        runner: (any CLIRunnerProtocol)? = FakeCLIRunner()
    ) async throws -> (ActionStripViewModel, [String: Int64]) {
        let (pool, path) = try TestDatabase.createPool()
        poolPaths.append(path)
        let ids = try await pool.write { db in
            try seed(db, folders)
        }
        let vm = viewModel(pool, runner: runner)
        await vm.folderMenu.reload()
        XCTAssertGreaterThan(vm.folderMenu.tree.folders.count, 1, "the folder menu fixture's first read")
        return (vm, ids)
    }

    private static func viewModel(_ pool: DatabasePool, runner: (any CLIRunnerProtocol)?) -> ActionStripViewModel {
        let defaults = UserDefaults(suiteName: defaultsSuite) ?? .standard
        defaults.removePersistentDomain(forName: defaultsSuite)
        // Labeled: `findCLI` is the init's last closure.
        // swiftlint:disable:next trailing_closure
        return ActionStripViewModel(dbPool: pool, cliRunner: runner, defaults: defaults, findCLI: { nil })
    }

    /// Starts `start`, which may stay under way (a move the CLI holds), and
    /// waits until `done`, re-checked on each change of the model it reads:
    /// no run-loop spin, no deadline.
    static func reach(_ done: @escaping @MainActor () -> Bool, start: @escaping @MainActor () async -> Void) async {
        heldWrites.append(Task { await start() })
        await untilObserved(done)
    }

    nonisolated private static func seed(
        _ db: Database,
        _ folders: [Folder]
    ) throws -> [String: Int64] {
        try db.execute(sql: "INSERT INTO inbox_folders (kind, parent_id, slug, title, position) VALUES ('root', NULL, 'inbox', 'Inbox', 0)")
        let root = db.lastInsertedRowID
        try db.execute(sql: """
            INSERT INTO inbox_folders (kind, parent_id, slug, title, position)
            VALUES ('approvals', ?, 'needs-approval', 'Needs approval', 0)
            """, arguments: [root])
        try db.execute(sql: "INSERT INTO inbox_folder_state (id, revision) VALUES (1, 1)")
        var ids = ["inbox": root, "needs-approval": db.lastInsertedRowID]
        var position = 1
        func insert(_ slug: String, _ title: String, icon: String, parent: Int64, hidden: Bool = false) throws {
            let topLevel = parent == root
            try db.execute(sql: """
                INSERT INTO inbox_folders (kind, parent_id, slug, title, icon, position, hidden)
                VALUES ('owner', ?, ?, ?, ?, ?, ?)
                """, arguments: [parent, slug, title, icon, topLevel ? position : 0, hidden])
            if topLevel { position += 1 }
            ids[slug] = db.lastInsertedRowID
        }
        for folder in folders {
            switch folder {
            case .release: try insert("release", "Release acme 2.0", icon: "flag", parent: root)
            case .shortRelease: try insert("release", "Release", icon: "flag", parent: root)
            case .blockers: try insert("blockers", "Blockers", icon: "shippingbox", parent: ids["release"] ?? root)
            case .team: try insert("team", "Team", icon: "person.2", parent: root)
            case .oldSprint: try insert("old-sprint", "Old sprint", icon: "shippingbox", parent: root, hidden: true)
            }
        }
        return ids
    }

    // MARK: - The states

    /// The view model with its folder menu in `state`, reached through the
    /// menu model's own presses.
    static func reached(_ state: String) async throws -> ActionStripViewModel {
        switch state {
        case "hidden-shown":
            let (vm, _) = try await model([.release, .oldSprint])
            let menu = vm.folderMenu
            await menu.perform(.showHiddenFolders, folderID: menu.tree.root.id)
            XCTAssertTrue(menu.showsHidden, "Show Hidden Folders")
            return vm
        case "new-folder":
            let (vm, _) = try await model([.release])
            vm.folderMenu.beginCreate(parent: nil)
            vm.folderMenu.editDraft("Team")
            return vm
        case "drag":
            let (vm, ids) = try await model([.team, .release])
            let team = try XCTUnwrap(ids["team"]), release = try XCTUnwrap(ids["release"])
            vm.folderMenu.beginDrag(team)
            vm.folderMenu.dragOver(InboxFolderDrop(targetID: release, placement: .before))
            XCTAssertNotNil(vm.folderMenu.dropIndicator)
            return vm
        case "changed":
            let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(
                code: 1, stderr: "the Inbox menu changed — reload it and try again (revision 2, you had 1)"))
            let (vm, ids) = try await model([.release], runner: runner)
            await vm.folderMenu.setIcon(try XCTUnwrap(ids["release"]), icon: "bolt")
            XCTAssertEqual(vm.folderMenu.note, .menuChanged, "the reload line")
            return vm
        case "cli-unavailable":
            return try await model([.release], runner: nil).0
        case "write-refused":
            let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(
                code: 1, stderr: #"a folder named "Release" already exists here"#))
            let (vm, _) = try await model([.shortRelease], runner: runner)
            vm.folderMenu.beginCreate(parent: nil)
            vm.folderMenu.editDraft("Release")
            await vm.folderMenu.commitDraft()
            XCTAssertNotNil(vm.folderMenu.draft?.error, "the refusal")
            return vm
        case "move-pending":
            let runner = FakeCLIRunner()
            runner.blockUntilCancelled = true
            let (vm, ids) = try await model([.release, .team], runner: runner)
            let menu = vm.folderMenu
            let team = try XCTUnwrap(ids["team"]), release = try XCTUnwrap(ids["release"])
            menu.beginDrag(team)
            await reach({ menu.pendingMoveID != nil }, start: {
                await menu.drop(team, onto: InboxFolderDrop(targetID: release, placement: .before))
            })
            return vm
        case "delete-confirm":
            // Release (3) with three routed automations and five artifacts,
            // read from Go's case and its feed.
            let (pool, path) = try TestDatabase.createPool()
            poolPaths.append(path)
            let tower = try FeedCaseTransport.seeded("desktop_shot_folder_menu_delete", pool: pool)
            let vm = viewModel(pool, runner: FakeCLIRunner())
            await vm.follow(tower)
            let release: Int64 = 3
            vm.folderMenu.select(release)
            vm.folderMenu.askDelete(release)
            XCTAssertNotNil(vm.folderMenu.deleteConfirmation)
            return vm
        default:
            throw ShotError.unknown(state)
        }
    }

    enum ShotError: Error { case unknown(String) }
}

/// A popover's surface for a shot (a real popover does not render in one).
private extension View {
    func shotPopover() -> some View {
        popoverSurface()
            .background(Surface.window, in: RoundedRectangle(cornerRadius: Radius.row))
            .card(fill: nil)
    }
}
