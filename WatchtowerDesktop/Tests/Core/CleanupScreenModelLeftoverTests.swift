import XCTest
import WatchtowerCore

/// The Clean Up screen's **Not worktrees** section (spec
/// 2026-11-28-cleanup-orphans-and-followups §1): one row per leftover, its
/// own filter, its own tick, its own nouns, and every text it shows.
final class CleanupScreenModelLeftoverTests: XCTestCase {
    private typealias Item = SessionCleanupItem
    private typealias Model = CleanupScreenModel

    private let now = Date(timeIntervalSince1970: 1_800_000_000)
    private let day: TimeInterval = 86400
    private let root = "/work/acme/.claude/worktrees/"

    private func leftover(
        _ name: String,
        detail: String = "dir",
        gb: Double? = 1,
        hoursAgo: Double = 72,
        keep reason: String? = nil
    ) -> Item {
        Item(
            key: "leftover:\(root)\(name)", kind: .leftover, name: name,
            bytes: gb.map { Int64($0 * 1_000_000_000) } ?? 0, bytesKnown: gb != nil,
            action: reason == nil ? .remove : .keep,
            reason: SessionCleanupReason(code: reason ?? "leftover"), detail: detail,
            modifiedAt: now.addingTimeInterval(-hoursAgo * 3600)
        )
    }

    private func worktree(_ name: String) -> Item {
        Item(
            key: "worktree:\(root)\(name)", kind: .worktree, name: name, branch: "wt/\(name)",
            bytes: 2_000_000_000, bytesKnown: true, action: .remove, origin: .placed,
            lastCommitAt: now.addingTimeInterval(-9 * day), merged: true
        )
    }

    private func model(_ items: [Item], checking: Set<String> = [], sizing: Set<String> = []) -> Model {
        Model(items: items, checking: checking, sizing: sizing, now: now)
    }

    private func leftovers(_ model: Model, _ filters: CleanupFilters = CleanupFilters()) -> [CleanupRow] {
        model.leftoverRows(filters: filters, sort: .size, ascending: false)
    }

    private func filters(_ kind: CleanupFilters.Kind, search: String = "") -> CleanupFilters {
        var filters = CleanupFilters()
        filters.kind = kind
        filters.search = search
        return filters
    }

    // MARK: Decoding

    func testLeftoverKindAndModifiedAtDecode() throws {
        let json = #"{"key":"leftover:/w/.claude/worktrees/x","kind":"leftover","name":"x","detail":"file","#
            + #""action":"remove","reason":"leftover","modified_at":"2026-11-25T10:00:00.5Z"}"#
        let item = try JSONDecoder().decode(Item.self, from: Data(json.utf8))
        XCTAssertEqual(item.kind, .leftover)
        XCTAssertTrue(item.kind.isKnown)
        XCTAssertEqual(item.detail, "file")
        XCTAssertEqual(try XCTUnwrap(item.modifiedAt).timeIntervalSince1970, 1_795_600_800.5, accuracy: 0.01)
        let bare = try JSONDecoder().decode(Item.self, from: Data(#"{"kind":"leftover","modified_at":"soon"}"#.utf8))
        XCTAssertNil(bare.modifiedAt)
    }

    // MARK: Rows

    func testEachLeftoverIsARowOfItsOwnOutsideTheGroups() {
        let lone = leftover("release-0.31.0")
        let log = leftover("wt-merge.log", detail: "file", gb: 0.048, hoursAgo: 3)
        let m = model([worktree("billing"), lone, log])
        let groups = m.rows(filters: CleanupFilters(), sort: .size, ascending: false)
        XCTAssertEqual((groups.canGo + groups.kept).map(\.id), ["worktree:\(root)billing"])
        let rows = leftovers(m)
        XCTAssertEqual(rows.map(\.id), [lone.key, log.key])
        XCTAssertEqual(rows.map(\.title), ["release-0.31.0", "wt-merge.log"])
        XCTAssertEqual(rows.map(\.subtitle), ["folder", "file"])
        XCTAssertEqual(rows.map(\.sizeText), ["~1.0 GB", "~48 MB"])
        XCTAssertEqual(rows.map(\.lastCommitText), ["Changed 3 days ago", "Changed 3 hours ago"])
        XCTAssertEqual(rows.map(\.ownerText), ["—", "—"])
        XCTAssertEqual(rows.map(\.applyKeys), [[lone.key], [log.key]])
        XCTAssertTrue(rows.allSatisfy { $0.canChoose && $0.state == .leftover })
        XCTAssertTrue(m.hasLeftovers)
        XCTAssertFalse(model([worktree("billing")]).hasLeftovers)
    }

    func testEachDetailHasItsTag() {
        let m = model([
            leftover("a-dir"), leftover("b-file", detail: "file"), leftover("c-link", detail: "link", keep: "leftover_symlink"),
            leftover("d-agent", detail: "former_worktree"),
            leftover("e.removing-by-watchtower-ab12", detail: "interrupted_removal")
        ])
        let tags = Dictionary(uniqueKeysWithValues: leftovers(m).map { ($0.title, $0.subtitle) })
        XCTAssertEqual(tags, [
            "a-dir": "folder", "b-file": "file", "c-link": "link", "d-agent": "former worktree",
            "e.removing-by-watchtower-ab12": "interrupted removal"
        ])
    }

    func testAMeasuringLeftoverShowsThePlaceholder() {
        let item = leftover("scratch", gb: nil)
        let rows = leftovers(model([item], sizing: [item.key]))
        XCTAssertEqual(rows.first?.sizeText, "measuring")
        XCTAssertEqual(rows.first?.sizePending, true)
        XCTAssertNil(rows.first?.bytes)
    }

    func testKeptLeftoversReadTheirReasonAndCannotBeChosen() {
        let m = model([
            leftover("link", keep: "leftover_symlink"),
            leftover("clone", keep: "leftover_git_data"),
            leftover("fresh", keep: "leftover_recent"),
            leftover("fifo", keep: "leftover_special"),
            leftover("busy", keep: "process_running")
        ])
        let rows = leftovers(m, filters(.all))
        let states = Dictionary(uniqueKeysWithValues: rows.map { ($0.title, $0.state) })
        XCTAssertEqual(states["link"], .kept("A link, not a folder"))
        XCTAssertEqual(states["clone"], .kept("Has git data of its own"))
        XCTAssertEqual(states["fresh"], .kept("Changed in the last hour"))
        XCTAssertEqual(states["fifo"], .kept("Not a regular file or folder"))
        XCTAssertEqual(states["busy"], .kept("A process is running in it"))
        XCTAssertTrue(rows.allSatisfy { !$0.canChoose && $0.applyKeys.isEmpty })
        // The Kept group's summary is the worktrees' and branches' alone.
        XCTAssertEqual(m.keptSummary(), "")
        XCTAssertNil(m.emptyKeptText())
    }

    func testAFailedLeftoverShowsItsError() {
        var item = leftover("scratch")
        item.error = "permission denied"
        XCTAssertEqual(leftovers(model([item])).first?.state, .failed("permission denied"))
    }

    // MARK: Filters

    func testTheSectionShowsUnderAllAndLeftoversOnly() {
        let m = model([worktree("billing"), leftover("release")])
        XCTAssertEqual(leftovers(m, filters(.all)).count, 1)
        XCTAssertEqual(leftovers(m, filters(.leftovers)).count, 1)
        XCTAssertTrue(leftovers(m, filters(.worktrees)).isEmpty)
        XCTAssertTrue(leftovers(m, filters(.branches)).isEmpty)
        let groups = m.rows(filters: filters(.leftovers), sort: .size, ascending: false)
        XCTAssertTrue(groups.canGo.isEmpty && groups.kept.isEmpty)
    }

    func testSearchMatchesNamesAndTheOtherFiltersDoNotApply() {
        let m = model([leftover("release-0.31.0"), leftover("scratch")])
        var narrow = filters(.leftovers, search: "RELEASE")
        narrow.age = .days90
        narrow.owner = .session
        narrow.mergedOnly = true
        XCTAssertEqual(leftovers(m, narrow).map(\.title), ["release-0.31.0"])
        XCTAssertTrue(leftovers(m, filters(.leftovers, search: "node_modules")).isEmpty)
        XCTAssertEqual(Model.noLeftoversMatch, "No leftovers match")
    }

    func testSectionTexts() {
        XCTAssertEqual(Model.leftoverSectionTitle, "Not worktrees")
        XCTAssertEqual(Model.leftoverSectionSubtitle, "Folders and files git does not know")
    }

    // MARK: Ticking

    /// PROJ-18 amendment 2026-11-28: Select All That Can Go never ticks a
    /// leftover; each is ticked by itself.
    func testProj18_LeftoverNeedsItsOwnTick() {
        let wt = worktree("billing")
        let item = leftover("release")
        let m = model([wt, item])
        XCTAssertEqual(m.selectAll(filters: CleanupFilters(), into: []), [wt.key])
        XCTAssertEqual(m.selectAll(filters: filters(.leftovers), into: []), [])
        // A ⇧-range never reaches one: clicked with ⇧, a leftover ticks alone.
        let other = leftover("scratch")
        let both = model([wt, item, other])
        let rows = both.rows(filters: CleanupFilters(), sort: .size, ascending: false).canGo + leftovers(both)
        XCTAssertEqual(both.tickRange(from: wt.key, to: other.key, in: rows, on: true, ticks: []), [other.key])
        XCTAssertEqual(both.tickRange(from: item.key, to: wt.key, in: rows, on: true, ticks: []), [wt.key])
        // Ticked by itself, it is sent.
        XCTAssertEqual(both.applyKeys(for: [item.key]), [item.key])
    }

    // MARK: Totals and confirmation

    func testFooterAndConfirmationCountFoldersAndFiles() {
        let wt = worktree("billing")
        let dir = leftover("release", gb: 1.9)
        let dir2 = leftover("scratch", gb: 0.6)
        let log = leftover("wt-merge.log", detail: "file", gb: 0.048)
        let m = model([wt, dir, dir2, log])
        XCTAssertEqual(m.totalText(for: [dir.key]), "1 folder · ~1.9 GB")
        XCTAssertEqual(m.totalText(for: [dir.key, log.key]), "1 folder, 1 file · ~1.9 GB")
        XCTAssertEqual(m.totalText(for: [wt.key, dir.key, dir2.key]), "1 worktree, 2 folders · ~4.5 GB")
        XCTAssertEqual(m.confirmationTitle(for: [dir.key, log.key]), "Remove 1 folder and 1 file (~1.9 GB)?")
        let logs = model([log, leftover("b.log", detail: "file", gb: nil)])
        XCTAssertEqual(logs.totalText(for: [log.key, "leftover:\(root)b.log"]), "2 files · ~48 MB, some sizes unknown")
    }

    func testTheConfirmationListsTickedLeftoversWithTheWarning() {
        let wt = worktree("billing")
        let dir = leftover("release")
        let log = leftover("wt-merge.log", detail: "file")
        let m = model([wt, dir, log])
        XCTAssertEqual(m.tickedLeftoverNames(for: [wt.key, dir.key, log.key]), ["release", "wt-merge.log"])
        XCTAssertEqual(m.tickedLeftoverNames(for: [wt.key]), [])
        XCTAssertEqual(Model.leftoverWarning, "These are not worktrees; their contents are deleted.")
    }

    func testAFormerWorktreeAddsItsLineAfterTheNotWorktreesLine() {
        let wt = worktree("billing")
        let dir = leftover("release")
        let former = leftover("agent-9d1e", detail: "former_worktree")
        let m = model([wt, dir, former])
        XCTAssertEqual(m.leftoverWarnings(for: [wt.key]), [])
        XCTAssertEqual(m.leftoverWarnings(for: [dir.key]), ["These are not worktrees; their contents are deleted."])
        XCTAssertEqual(m.leftoverWarnings(for: [dir.key, former.key]), [
            "These are not worktrees; their contents are deleted.",
            "Former worktrees have lost their git record; uncommitted changes in them cannot be checked."
        ])
        // A former worktree is a folder in the counts.
        XCTAssertEqual(m.confirmationTitle(for: [dir.key, former.key]), "Remove 2 folders (~2.0 GB)?")
    }

    func testTheResultCountsRemovedLeftovers() {
        var gone = leftover("release", gb: 1.9)
        gone.done = true
        var failed = leftover("scratch")
        failed.error = "permission denied"
        let plan = SessionCleanupPlan(mode: "apply", sweep: true, items: [gone, failed],
                                      removedBytes: 1_900_000_000, removedBytesKnown: true)
        let result = Model.resultText(plan, sent: [gone.key, failed.key])
        XCTAssertEqual(result.freed, "Freed ~1.9 GB · removed 1 folder")
        XCTAssertNil(result.kept)
    }
}
