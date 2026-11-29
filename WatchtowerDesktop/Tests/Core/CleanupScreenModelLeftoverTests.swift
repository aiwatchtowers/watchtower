import XCTest
import WatchtowerCore

/// The Clean Up screen's **Not worktrees** section (spec
/// 2026-11-28-cleanup-orphans-and-followups §1): one row per leftover, its
/// own filter, its own tick, its own nouns, and every text it shows. The
/// rows come from Go's own sweep plan (`leftover_plan.json`, written by
/// `TestLeftoverPlanFixture`) and apply stream (`leftover_apply.jsonl`,
/// `TestCleanupCmd_LeftoverApplyStreamGolden`): no hand-written JSON here.
final class CleanupScreenModelLeftoverTests: XCTestCase {
    private typealias Item = SessionCleanupItem
    private typealias Model = CleanupScreenModel

    static let testdata = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Core
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerDesktop
        .deletingLastPathComponent() // repository root
        .appendingPathComponent("internal/sessioncleanup/testdata")

    /// The Go fixture's clock (`leftoverNow`).
    private let now = ISO8601DateFormatter().date(from: "2026-11-28T12:00:00Z") ?? Date()

    // MARK: Fixtures

    static func goPlan() throws -> SessionCleanupPlan {
        let data = try Data(contentsOf: testdata.appendingPathComponent("leftover_plan.json"))
        return try JSONDecoder().decode(SessionCleanupPlan.self, from: data)
    }

    /// Every line of the apply stream, each a known event.
    static func goApplyStream() throws -> [SessionCleanupEvent] {
        let text = try String(contentsOf: testdata.appendingPathComponent("leftover_apply.jsonl"), encoding: .utf8)
        let lines = text.split(separator: "\n").map(String.init)
        let events = lines.compactMap(SessionCleanupEvent.decode(line:))
        XCTAssertEqual(events.count, lines.count, "a line of leftover_apply.jsonl did not decode")
        return events
    }

    private func items() throws -> [Item] { try Self.goPlan().items }

    private func item(_ name: String) throws -> Item {
        try XCTUnwrap(items().first { $0.name == name }, "leftover_plan.json has no \(name)")
    }

    private func key(_ name: String) throws -> String { try item(name).key }

    private static let interrupted = "release-1.removing-by-watchtower-0a1b2c3d4e5f6071"

    private func model(_ items: [Item], checking: Set<String> = [], sizing: Set<String> = []) -> Model {
        Model(items: items, checking: checking, sizing: sizing, now: now)
    }

    private func leftovers(
        _ model: Model,
        _ filters: CleanupFilters = CleanupFilters(),
        sort: CleanupSort = .name,
        ascending: Bool = true
    ) -> [CleanupRow] {
        model.leftoverRows(filters: filters, sort: sort, ascending: ascending)
    }

    private func filters(_ kind: CleanupFilters.Kind, search: String = "") -> CleanupFilters {
        var filters = CleanupFilters()
        filters.kind = kind
        filters.search = search
        return filters
    }

    // MARK: Decoding

    func testGoPlanDecodesLeftoverKindAndModifiedAt() throws {
        let plan = try Self.goPlan()
        let leftovers = plan.items.filter { $0.kind == .leftover }
        XCTAssertEqual(leftovers.count, 9)
        XCTAssertTrue(leftovers.allSatisfy { $0.kind.isKnown && $0.kind.isSized && $0.modifiedAt != nil })
        XCTAssertEqual(try item("fresh").modifiedAt, ISO8601DateFormatter().date(from: "2026-11-28T11:50:00Z"))
        // Every leftover reason is a known code (T1 added them to Go and here).
        for item in leftovers {
            guard case .known = item.reason else { return XCTFail("\(item.name): unknown reason \(String(describing: item.reason))") }
        }
        XCTAssertEqual(try item("own-repo").reason, .known(.leftoverGitData))
        XCTAssertEqual(try item("linked").reason, .known(.leftoverSymlink))
        XCTAssertEqual(try item("fresh").reason, .known(.leftoverRecent))
        XCTAssertEqual(try item("pipe").reason, .known(.leftoverSpecial))
        XCTAssertEqual(try item("scratch").reason, .known(.leftover))
    }

    // MARK: Rows

    func testEachLeftoverIsARowOfItsOwnOutsideTheGroups() throws {
        let m = model(try items())
        let groups = m.rows(filters: CleanupFilters(), sort: .name, ascending: true)
        // The worktree (its branch paired into its row) alone.
        XCTAssertEqual((groups.canGo + groups.kept).map(\.id), [try key("agent-live")])
        let rows = leftovers(m)
        XCTAssertEqual(rows.map(\.title), [
            "agent-gone", "build.log", "busy", "fresh", "linked", "own-repo", "pipe", Self.interrupted, "scratch"
        ])
        XCTAssertEqual(rows.map(\.subtitle), [
            "former worktree", "file", "folder", "folder", "link", "folder", "file", "interrupted removal", "folder"
        ])
        XCTAssertEqual(rows.map(\.sizeText), [
            "size unknown", "~4.1 KB", "size unknown", "size unknown", "size unknown", "size unknown",
            "size unknown", "~900 MB", "~120 KB"
        ])
        XCTAssertEqual(rows.map(\.lastCommitText), [
            "Changed 2 hours ago", "Changed 2 hours ago", "Changed 2 hours ago", "Changed 10 min ago",
            "Changed 2 hours ago", "Changed 2 hours ago", "Changed 2 hours ago", "Changed 1 min ago",
            "Changed 2 hours ago"
        ])
        XCTAssertTrue(rows.allSatisfy { $0.ownerText == "—" && !$0.hasOwner && $0.branchNote == nil })
        let removable = rows.filter(\.canChoose)
        XCTAssertEqual(removable.map(\.title), ["agent-gone", "build.log", Self.interrupted, "scratch"])
        XCTAssertTrue(removable.allSatisfy { $0.state == .leftover && $0.applyKeys == [$0.id] })
        XCTAssertTrue(m.hasLeftovers)
    }

    func testTheSizeSortPutsUnknownSizesLast() throws {
        let rows = leftovers(model(try items()), sort: .size, ascending: false)
        XCTAssertEqual(Array(rows.map(\.title).prefix(3)), [Self.interrupted, "scratch", "build.log"])
    }

    func testAMeasuringLeftoverShowsThePlaceholder() throws {
        let gone = try item("agent-gone")
        let checkedOnly = try item("scratch")
        let m = model(try items(), checking: [checkedOnly.key], sizing: [gone.key])
        let rows = Dictionary(uniqueKeysWithValues: leftovers(m).map { ($0.title, $0) })
        XCTAssertEqual(rows["agent-gone"]?.sizeText, "measuring")
        XCTAssertEqual(rows["agent-gone"]?.sizePending, true)
        XCTAssertNil(rows["agent-gone"]?.bytes)
        XCTAssertEqual(rows["agent-gone"]?.canChoose, true)
        // Still being checked: the checking placeholder, no tick yet.
        XCTAssertEqual(rows["scratch"]?.sizeText, "checking")
        XCTAssertEqual(rows["scratch"]?.state, .checking)
        XCTAssertEqual(rows["scratch"]?.canChoose, false)
    }

    func testKeptLeftoversReadTheirReasonAndCannotBeChosen() throws {
        let m = model(try items())
        let rows = leftovers(m).filter {
            if case .kept = $0.state { return true }
            return false
        }
        let states: [String: CleanupRowState] = Dictionary(uniqueKeysWithValues: rows.map { ($0.title, $0.state) })
        XCTAssertEqual(states, [
            "busy": .kept("A process is running in it"),
            "fresh": .kept("Changed in the last hour"),
            "linked": .kept("A link, not a folder"),
            "own-repo": .kept("Has git data of its own"),
            "pipe": .kept("Not a regular file or folder")
        ])
        XCTAssertTrue(rows.allSatisfy { !$0.canChoose && $0.applyKeys.isEmpty })
        // The Kept group's summary is the worktrees' and branches' alone.
        XCTAssertEqual(m.keptSummary(), "")
        XCTAssertNil(m.emptyKeptText())
    }

    func testAFailedLeftoverShowsItsError() throws {
        var failed = try item("scratch")
        failed.error = "deleting: permission denied"
        let row = leftovers(model([failed])).first
        XCTAssertEqual(row?.state, .failed("deleting: permission denied"))
        XCTAssertEqual(row?.canChoose, false)
    }

    // MARK: Filters

    func testTheSectionShowsUnderAllAndLeftoversOnly() throws {
        let m = model(try items())
        XCTAssertTrue(m.showsLeftoverSection(filters: filters(.all)))
        XCTAssertTrue(m.showsLeftoverSection(filters: filters(.leftovers)))
        XCTAssertFalse(m.showsLeftoverSection(filters: filters(.worktrees)))
        XCTAssertFalse(m.showsLeftoverSection(filters: filters(.branches)))
        XCTAssertEqual(leftovers(m, filters(.leftovers)).count, 9)
        XCTAssertTrue(leftovers(m, filters(.worktrees)).isEmpty)
        XCTAssertTrue(leftovers(m, filters(.branches)).isEmpty)
        // The Leftovers filter shows the section alone.
        XCTAssertFalse(Model.showsWorktreeGroups(filters: filters(.leftovers)))
        XCTAssertTrue(Model.showsWorktreeGroups(filters: filters(.all)))
        let groups = m.rows(filters: filters(.leftovers), sort: .size, ascending: false)
        XCTAssertTrue(groups.canGo.isEmpty && groups.kept.isEmpty)
    }

    /// An older CLI never sends `leftover`: no section, under any filter.
    func testNoLeftoverItemNoSection() throws {
        let m = model(try items().filter { $0.kind != .leftover })
        XCTAssertFalse(m.hasLeftovers)
        XCTAssertFalse(m.showsLeftoverSection(filters: filters(.all)))
        XCTAssertFalse(m.showsLeftoverSection(filters: filters(.leftovers)))
        XCTAssertTrue(leftovers(m).isEmpty)
    }

    func testSearchMatchesNamesAndTheOtherFiltersDoNotApply() throws {
        let m = model(try items())
        var narrow = filters(.leftovers, search: "SCRATCH")
        narrow.age = .days90
        narrow.owner = .session
        narrow.mergedOnly = true
        XCTAssertEqual(leftovers(m, narrow).map(\.title), ["scratch"])
        // The section stays, empty, with its line.
        let none = filters(.leftovers, search: "node_modules")
        XCTAssertTrue(leftovers(m, none).isEmpty)
        XCTAssertTrue(m.showsLeftoverSection(filters: none))
        XCTAssertEqual(Model.noLeftoversMatch, "No leftovers match")
    }

    func testSectionTexts() {
        XCTAssertEqual(Model.leftoverSectionTitle, "Not worktrees")
        XCTAssertEqual(Model.leftoverSectionSubtitle, "Folders and files git does not know")
    }

    // MARK: Ticking

    /// PROJ-18 amendment 2026-11-28: Select All That Can Go never ticks a
    /// leftover; each is ticked by itself.
    func testProj18_LeftoverNeedsItsOwnTick() throws {
        let m = model(try items())
        let worktree = try key("agent-live")
        XCTAssertEqual(m.selectAll(filters: CleanupFilters(), into: []), [worktree])
        XCTAssertEqual(m.selectAll(filters: filters(.leftovers), into: []), [])
        // A ⇧-range never reaches one: clicked with ⇧, a leftover ticks alone.
        let rows = m.rows(filters: CleanupFilters(), sort: .name, ascending: true).canGo + leftovers(m)
        let scratch = try key("scratch"), gone = try key("agent-gone")
        XCTAssertEqual(m.tickRange(from: worktree, to: scratch, in: rows, on: true, ticks: []), [scratch])
        XCTAssertEqual(m.tickRange(from: gone, to: scratch, in: rows, on: true, ticks: []), [scratch])
        XCTAssertEqual(m.tickRange(from: gone, to: worktree, in: rows, on: true, ticks: []), [worktree])
        // Ticked by itself, it is sent; a kept one never is.
        XCTAssertEqual(m.applyKeys(for: [scratch]), [scratch])
        XCTAssertEqual(m.applyKeys(for: [try key("own-repo")]), [])
        XCTAssertEqual(m.liveTicks([scratch, try key("busy")]), [scratch])
    }

    // MARK: Totals and confirmation

    func testFooterAndConfirmationCountFoldersAndFiles() throws {
        let m = model(try items())
        let scratch = try key("scratch"), log = try key("build.log"), gone = try key("agent-gone")
        let interrupted = try key(Self.interrupted), worktree = try key("agent-live")
        XCTAssertEqual(m.totalText(for: [scratch]), "1 folder · ~120 KB")
        XCTAssertEqual(m.totalText(for: [log]), "1 file · ~4.1 KB")
        XCTAssertEqual(m.totalText(for: [scratch, log]), "1 folder, 1 file · ~124 KB")
        XCTAssertEqual(m.totalText(for: [gone]), "1 folder · size unknown")
        XCTAssertEqual(m.totalText(for: [scratch, log, gone, interrupted]),
                       "3 folders, 1 file · ~900 MB, some sizes unknown")
        XCTAssertEqual(m.confirmationTitle(for: [scratch, log]), "Remove 1 folder and 1 file (~124 KB)?")
        // With the worktree and its branch: Go's own summary's counts and size.
        XCTAssertEqual(m.confirmationTitle(for: [worktree, scratch, log, gone, interrupted]),
                       "Remove 1 worktree, 1 branch, 3 folders and 1 file (~902 MB, some sizes unknown)?")
        // A kept leftover's tick counts for nothing.
        XCTAssertEqual(m.totalText(for: [try key("own-repo")]), "Nothing selected")
    }

    func testTheConfirmationListsTickedLeftoversWithTheWarning() throws {
        let m = model(try items())
        let worktree = try key("agent-live"), scratch = try key("scratch"), log = try key("build.log")
        let ticked = m.tickedLeftovers(for: [worktree, scratch, log])
        XCTAssertEqual(ticked.names, [CleanupNamedLine(id: log, text: "build.log"), CleanupNamedLine(id: scratch, text: "scratch")])
        XCTAssertNil(ticked.more)
        XCTAssertTrue(m.tickedLeftovers(for: [worktree]).names.isEmpty)
        XCTAssertEqual(m.leftoverWarnings(for: [worktree]), [])
        XCTAssertEqual(m.leftoverWarnings(for: [scratch, log]), ["These are not worktrees; their contents are deleted."])
        XCTAssertEqual(Model.leftoverWarning, "These are not worktrees; their contents are deleted.")
    }

    func testAFormerWorktreeAddsItsLineAfterTheNotWorktreesLine() throws {
        let m = model(try items())
        let scratch = try key("scratch"), gone = try key("agent-gone")
        XCTAssertEqual(m.leftoverWarnings(for: [scratch, gone]), [
            "These are not worktrees; their contents are deleted.",
            "Former worktrees have lost their git record; uncommitted changes in them cannot be checked."
        ])
        XCTAssertEqual(Model.formerWorktreeWarning,
                       "Former worktrees have lost their git record; uncommitted changes in them cannot be checked.")
        // A former worktree and an interrupted removal are folders in the counts.
        XCTAssertEqual(m.confirmationTitle(for: [gone, try key(Self.interrupted)]),
                       "Remove 2 folders (~900 MB, some sizes unknown)?")
    }

    // MARK: Apply results

    /// A result row's `detail` is the re-check's words: the row keeps the
    /// plan row's tag, change time and size (spec §1, T1's contract).
    func testAResultRowKeepsThePlanRowsTagDateAndSize() throws {
        guard case let .done(result)? = try Self.goApplyStream().last else { return XCTFail("no done line") }
        let recheck = try XCTUnwrap(result.items.first { $0.reason == .known(.checkFailed) })
        XCTAssertEqual(recheck.detail, "replaced since the check")
        XCTAssertNil(recheck.modifiedAt)
        var plan = try item("scratch")
        plan.key = recheck.key
        let settled = recheck.settled(over: plan)
        XCTAssertEqual(settled.detail, "dir")
        XCTAssertEqual(settled.modifiedAt, plan.modifiedAt)
        XCTAssertEqual(settled.bytes, 120_000)
        XCTAssertTrue(settled.bytesKnown)
        XCTAssertEqual(settled.reason, .known(.checkFailed))
        // A worktree's result row is taken as it is.
        let worktree = try item("agent-live")
        var result2 = worktree
        result2.detail = "moved"
        XCTAssertEqual(result2.settled(over: worktree), result2)
    }

    /// A leftover the re-check kept is in the changed state, and the result
    /// bar counts the removed one as a folder.
    func testARecheckedLeftoverIsChangedSinceTheCheck() throws {
        guard case let .done(result)? = try Self.goApplyStream().last else { return XCTFail("no done line") }
        let recheck = try XCTUnwrap(result.items.first { $0.reason == .known(.checkFailed) })
        let removed = try XCTUnwrap(result.items.first(where: \.done))
        var plan = try item("scratch")
        plan.key = recheck.key
        let row = leftovers(model([recheck.settled(over: plan)])).first
        // Go's words for the re-check's cause (final review F8); the
        // summary keeps its "changed since the check" group.
        XCTAssertEqual(row?.state, .changedSinceCheck("Replaced since the check"))
        XCTAssertEqual(row?.canChoose, false)
        let text = Model.resultText(result, sent: [recheck.key, removed.key])
        XCTAssertEqual(text.freed, "Freed ~4.1 KB · removed 1 folder")
        XCTAssertEqual(text.kept, "kept 1 — changed since the check")
    }

    // MARK: Fix round 1

    /// A plan-time `check_failed` (Go could not read a child) is a plain
    /// keep; only an apply's settled result reads "changed since the check".
    func testAPlanTimeCheckFailedLeftoverIsKeptNotChanged() throws {
        var unreadable = try item("scratch")
        unreadable.action = .keep
        unreadable.reason = .known(.checkFailed)
        XCTAssertEqual(leftovers(model([unreadable])).first?.state, .kept("Could not be checked"))
        XCTAssertFalse(unreadable.settledByApply)
        let settled = unreadable.settled(over: try item("scratch"))
        XCTAssertTrue(settled.settledByApply)
        XCTAssertEqual(leftovers(model([settled])).first?.state, .changedSinceCheck("Changed since the check"))
    }

    /// Two folders' leftovers of one name: identified by key, each row and
    /// confirmation line carries its folder.
    func testSameNamedLeftoversCarryTheirFolder() throws {
        let scratch = try item("scratch")
        XCTAssertEqual(scratch.leftoverFolder, "repo")
        XCTAssertTrue(scratch.leftoverPath.hasSuffix("/repo/.claude/worktrees/scratch"))
        var other = scratch
        other.key = scratch.key.replacingOccurrences(of: "<ino9>", with: "<ino10>")
            .replacingOccurrences(of: "/repo/", with: "/billing/")
        let m = model([scratch, other])
        let rows = leftovers(m)
        XCTAssertEqual(rows.map(\.title), ["scratch", "scratch"])
        XCTAssertEqual(Set(rows.map(\.subtitle)), ["folder · in repo", "folder · in billing"])
        let ticked = m.tickedLeftovers(for: [scratch.key, other.key]).names
        XCTAssertEqual(ticked.map(\.id), [scratch.key, other.key])
        XCTAssertEqual(ticked.map(\.text), ["scratch (repo)", "scratch (billing)"])
        // Different names in two folders of the bench: the folder shows too.
        var log = try item("build.log")
        log.key = log.key.replacingOccurrences(of: "/repo/", with: "/billing/")
        XCTAssertEqual(leftovers(model([scratch, log])).map(\.subtitle), ["file · in billing", "folder · in repo"])
        // One folder, distinct names: no qualifier (the Go fixture).
        XCTAssertFalse(leftovers(model(try items())).contains { $0.subtitle.contains(" in ") })
        // A key of another shape has no path and no folder.
        XCTAssertEqual(try item("agent-live").leftoverPath, "")
    }

    func testTheConfirmationMessageKeepsTheGitGuaranteeForGitItemsOnly() throws {
        let m = model(try items())
        let worktree = try key("agent-live"), scratch = try key("scratch")
        XCTAssertEqual(m.confirmationMessage(for: [worktree]),
                       "Each one is checked again right before it goes: anything with unsaved or unpushed work, "
                       + "or that changed since the check, is kept.")
        XCTAssertEqual(m.confirmationMessage(for: [scratch]),
                       "Each one is checked again right before it goes: one that was replaced, is in use, "
                       + "or changed at its top level in the last hour is kept. "
                       + "A change deeper inside a folder is not noticed.")
        XCTAssertEqual(m.confirmationMessage(for: [worktree, scratch]),
                       "Each one is checked again right before it goes. A worktree or branch with unsaved or "
                       + "unpushed work, or that changed since the check, is kept; so is a folder or file that was "
                       + "replaced, is in use, or changed at its top level in the last hour. "
                       + "A change deeper inside a folder is not noticed.")
        // An interrupted removal skips only the hour: one more sentence.
        let interrupted = try key(Self.interrupted)
        XCTAssertEqual(m.confirmationMessage(for: [scratch, interrupted]),
                       "Each one is checked again right before it goes: one that was replaced, is in use, "
                       + "or changed at its top level in the last hour is kept. "
                       + "A change deeper inside a folder is not noticed. "
                       + "An interrupted removal is finished unless it was replaced or is in use.")
        XCTAssertEqual(m.confirmationMessage(for: [worktree, interrupted]),
                       "Each one is checked again right before it goes. A worktree or branch with unsaved or "
                       + "unpushed work, or that changed since the check, is kept; so is a folder or file that was "
                       + "replaced, is in use, or changed at its top level in the last hour. "
                       + "A change deeper inside a folder is not noticed. "
                       + "An interrupted removal is finished unless it was replaced or is in use.")
        XCTAssertEqual(m.confirmationMessage(for: []), Model.worktreeMessage)
    }

    func testTheConfirmationNamesAtMostEightLeftovers() throws {
        let base = try item("scratch")
        let many = (1...11).map { index -> Item in
            var copy = base
            copy.key = base.key.replacingOccurrences(of: "scratch", with: "scratch-\(index)")
            copy.name = "scratch-\(index)"
            return copy
        }
        let ticked = model(many).tickedLeftovers(for: Set(many.map(\.key)))
        XCTAssertEqual(ticked.names.count, 8)
        XCTAssertEqual(ticked.names.map(\.text), (1...8).map { "scratch-\($0)" })
        XCTAssertEqual(ticked.more, "and 3 more")
        XCTAssertEqual(Model.confirmationNameLimit, 8)
        XCTAssertNil(model(Array(many.prefix(8))).tickedLeftovers(for: Set(many.map(\.key))).more)
    }

    func testTheLeftoversFilterFallsBackToAllWithoutLeftovers() throws {
        let none = model(try items().filter { $0.kind != .leftover })
        XCTAssertEqual(none.shownFilters(filters(.leftovers, search: "x")), filters(.all, search: "x"))
        let some = model(try items())
        XCTAssertEqual(some.shownFilters(filters(.leftovers)), filters(.leftovers))
        XCTAssertEqual(none.shownFilters(filters(.worktrees)), filters(.worktrees))
    }

    func testSelectAllIsOffUnderTheLeftoversFilter() {
        XCTAssertFalse(Model.canSelectAll(filters: filters(.leftovers)))
        XCTAssertTrue(Model.canSelectAll(filters: filters(.all)))
        XCTAssertTrue(Model.canSelectAll(filters: filters(.worktrees)))
    }

    func testPlanNotesShowInGosWords() {
        XCTAssertEqual(Model.noteLines([
            "Couldn't read .claude/worktrees: permission denied", " ", SessionCleanupPlan.subagentRecordsUnreadableNote
        ]), [
            "Couldn't read .claude/worktrees: permission denied",
            "Claude Code's subagent records could not be read; nothing was adopted from them."
        ])
        XCTAssertEqual(Model.noteLines([]), [])
    }

    /// Go names a `not_in_plan` row by its key: the plan row's name stays.
    func testANotInPlanResultKeepsThePlanRowsName() throws {
        let plan = try item("scratch")
        var result = plan
        result.name = plan.key
        result.action = .keep
        result.reason = .known(.notInPlan)
        result.detail = ""
        let settled = result.settled(over: plan)
        XCTAssertEqual(settled.name, "scratch")
        XCTAssertEqual(leftovers(model([settled])).first?.title, "scratch")
        // A worktree row named by its key too.
        let worktree = try item("agent-live")
        var gone = worktree
        gone.name = worktree.key
        XCTAssertEqual(gone.settled(over: worktree).name, "agent-live")
    }

    func testAnUnknownDetailHasNoTag() throws {
        var odd = try item("scratch")
        odd.detail = "git lists a worktree there now"
        XCTAssertEqual(leftovers(model([odd])).first?.subtitle, "")
    }

    // MARK: Final review

    /// F7: the checkout is everything before the fixed
    /// `/.claude/worktrees/<entry>` suffix, read from the end — an entry
    /// named `.claude` or `worktrees` included.
    func testLeftoverCheckoutIsReadFromTheEnd() throws {
        let scratch = try item("scratch")
        for entry in [".claude", "worktrees", "scratch"] {
            var named = scratch
            named.key = scratch.key.replacingOccurrences(of: "/.claude/worktrees/scratch",
                                                         with: "/.claude/worktrees/" + entry)
            XCTAssertEqual(named.leftoverCheckout.last, "repo", entry)
            XCTAssertEqual(named.leftoverFolder, "repo", entry)
        }
        var outside = scratch
        outside.key = scratch.key.replacingOccurrences(of: "/.claude/worktrees/scratch", with: "/.claude/scratch")
        XCTAssertEqual(outside.leftoverCheckout, [])
    }

    // MARK: Fix round 2

    /// Two checkouts named alike: the shortest path suffix that tells them
    /// apart labels each.
    func testCollidingFolderNamesGetTheShortestDistinguishingPath() throws {
        let scratch = try item("scratch")
        var first = scratch, second = scratch
        first.key = scratch.key.replacingOccurrences(of: "<base>/repo/", with: "<base>/clients/api/")
        second.key = scratch.key.replacingOccurrences(of: "<ino9>", with: "<ino10>")
            .replacingOccurrences(of: "<base>/repo/", with: "<base>/internal/api/")
        XCTAssertEqual(first.leftoverFolder, "api")
        XCTAssertEqual(first.leftoverCheckout.suffix(2), ["clients", "api"])
        let m = model([first, second])
        XCTAssertEqual(Set(leftovers(m).map(\.subtitle)), ["folder · in clients/api", "folder · in internal/api"])
        XCTAssertEqual(m.tickedLeftovers(for: [first.key, second.key]).names.map(\.text),
                       ["scratch (clients/api)", "scratch (internal/api)"])
        XCTAssertEqual(Model.folderLabels([["a", "x", "api"], ["b", "x", "api"], ["c", "web"]]),
                       ["a/x/api": "a/x/api", "b/x/api": "b/x/api", "c/web": "web"])
    }

    func testTheScreenSubtitleGuaranteesWorktreesAndBranchesOnly() {
        XCTAssertEqual(Model.screenSubtitle, "Nothing goes until you select it and confirm. A worktree or branch "
            + "with unsaved or unpushed work is never removed.")
    }

    func testManyNotesAreCappedWithAMoreLine() {
        let notes = (1...5).map { "note \($0)" }
        let shown = Model.shownNotes(notes)
        XCTAssertEqual(shown.lines, ["note 1", "note 2", "note 3"])
        XCTAssertEqual(shown.more, "and 2 more notes")
        XCTAssertEqual(Model.shownNotes(Array(notes.prefix(4))).more, "and 1 more note")
        XCTAssertNil(Model.shownNotes(Array(notes.prefix(3))).more)
        XCTAssertEqual(Model.shownNoteLimit, 3)
    }
}
