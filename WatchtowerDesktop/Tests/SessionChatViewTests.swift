import ChatWire
import XCTest
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerChatText
import WatchtowerTestSupport
@testable import ChatUI

@MainActor
final class SessionChatViewTests: XCTestCase {
    private func session(_ kind: TerminalSession.Kind = .codex) -> TerminalSession {
        TerminalSession(id: 1, projectID: 1, kind: kind, title: "", titleSource: .auto, targetID: nil,
                        folderPath: "/tmp", agentSessionID: nil, createdAt: "", lastActiveAt: "")
    }

    private func status(_ kind: SessionSwitcherPresentation.State.Kind, marked: Bool = false, at: String? = nil)
        -> SessionAgentStatus {
        SessionAgentStatus(sessionID: 1, workbenchID: 1, workbenchName: nil, title: "", state: .live(kind),
                           at: at, runMarked: marked)
    }

    func testFreshCodexKeepsTheTerminalWhileTypingThroughStartupAndALateStatusRead() {
        var row = session()
        let marked = status(.running, marked: true)
        let working = status(.working, at: "2026-12-05T07:00:00Z")
        // A short first turn can start and stop between successive reads.
        let stopped = status(.stopped, at: "2026-12-05T07:00:01Z")
        func location(_ status: SessionAgentStatus?, shown: Bool = false, draft: Bool = false) -> SessionChatView.StartupInput? {
            SessionChatView.StartupInput.location(session: row, live: true, status: status, terminalVisible: false,
                                                  terminalAlreadyShown: shown, hasDraft: draft)
        }

        XCTAssertEqual(location(nil), .inWorkchat, "a fresh session can start before its first poll or hook")
        XCTAssertEqual(location(marked, shown: true, draft: true), .inWorkchat, "SessionStart can arrive mid-word")
        row.agentSessionID = "known"
        XCTAssertEqual(location(nil, shown: true, draft: true), .inWorkchat, "the session row can arrive first")
        XCTAssertEqual(location(working, shown: true, draft: true), .inWorkchat, "preserve a partially typed message")
        XCTAssertNil(location(working, shown: true), "Return or clearing the draft releases the terminal")
        XCTAssertNil(location(stopped, shown: true), "a quick turn never strands the owner in Terminal")
        XCTAssertNil(location(working, draft: true), "a draft typed in another pane never reopens a settled Workchat")
        XCTAssertEqual(location(nil), .loading, "no transient terminal while an established session's status loads")
    }

    func testClearingOrSubmittingTheNativeDraftWakesTheStartupView() {
        let center = TerminalCenter()
        let submitOrClear: [() -> Void] = [{ center.ownerInput(1, [0x0D]) }, { center.clearPromptDraft(1) }]
        for release in submitOrClear {
            center.ownerInput(1, Array("x".utf8))
            let changed = expectation(description: "draft change")
            withObservationTracking {
                XCTAssertEqual(center.drafts[1]?.holdsText, true)
            } onChange: {
                changed.fulfill()
            }
            release()
            wait(for: [changed], timeout: 1)
            XCTAssertNotEqual(center.drafts[1]?.holdsText, true)
        }
    }

    func testReturningToWorkchatKeepsTheDraftInTheSameRunButNotAfterRestart() async throws {
        let process = FakeTerminalSession(pid: 0)
        let center = TerminalCenter { process }
        var row = session()
        let args = AgentLaunchArgs(binary: "/opt/bin/codex", pathPrepend: "", args: [])
        XCTAssertNotNil(center.start(row, fresh: true, launchArgs: args))
        let firstRun = try XCTUnwrap(center.runs[row.id])
        center.setWorkchatStartupTerminal(true, sessionID: row.id, run: firstRun)
        process.onOwnerInput?([0x0D])
        XCTAssertEqual(center.workchatStartupRuns[row.id], firstRun, "an empty Return can be for a startup prompt")
        process.onOwnerInput?(Array("first message".utf8))

        // The pane is gone while the row acquires its new conversation ID and the hook catches up.
        row.agentSessionID = "known"
        func reopen(_ state: SessionAgentStatus?) -> SessionChatView.StartupInput? {
            SessionChatView.StartupInput.location(
                session: row, live: center.liveIDs.contains(row.id), status: state, terminalVisible: false,
                terminalAlreadyShown: center.workchatStartupRuns[row.id] != nil,
                hasDraft: center.drafts[row.id]?.holdsText == true
            )
        }
        let working = status(.working, at: "2026-12-05T07:00:00Z")
        XCTAssertEqual(reopen(nil), .inWorkchat, "the row can arrive before the first hook")
        XCTAssertEqual(reopen(working), .inWorkchat, "returning to the pane keeps the native draft visible")
        process.onOwnerInput?([0x0D])
        XCTAssertNil(reopen(working), "submitting releases the inline terminal")
        process.onOwnerInput?(Array("another message".utf8))
        XCTAssertNil(reopen(working), "a later draft in Terminal does not reopen the startup pane")

        await center.close(sessionID: row.id)
        XCTAssertNil(reopen(nil), "an exited host does not advertise an inline terminal")
        XCTAssertNil(center.workchatStartupRuns[row.id])
        XCTAssertNotNil(center.start(row, fresh: true, launchArgs: args))
        XCTAssertNotEqual(center.runs[row.id], firstRun)
        center.setWorkchatStartupTerminal(true, sessionID: row.id, run: firstRun)
        XCTAssertEqual(reopen(nil), .loading, "an established row in a new run waits for its own status")
        XCTAssertEqual(reopen(status(.running, marked: true)), .inWorkchat, "the new run can need first input too")
        center.setWorkchatStartupTerminal(true, sessionID: row.id, run: try XCTUnwrap(center.runs[row.id]))
        process.onExit?(1)
        XCTAssertNil(center.workchatStartupRuns[row.id], "a host exit also drops the marker")
        XCTAssertNil(reopen(nil))
    }

    func testReturningWhileTheHostIsClosingShowsProgressUntilTheRunEnds() {
        func reopen(live: Bool, closing: Bool) -> SessionChatView.StartupInput? {
            SessionChatView.StartupInput.location(session: session(), live: live, status: nil,
                                                  terminalVisible: false, terminalAlreadyShown: true,
                                                  terminalClosing: closing, hasDraft: true)
        }
        XCTAssertEqual(reopen(live: true, closing: false), .inWorkchat)
        XCTAssertEqual(reopen(live: true, closing: true), .closing, "the old run is listed but its view has detached")
        XCTAssertNil(reopen(live: false, closing: false))
    }

    func testFirstInputUsesOnlyTheVisibleTerminalOfTheSameRunAndSession() {
        let chat = WorkspacePane.sessionChat(1)
        var layout = WorkspaceLayout.default
        layout.primary = .session(1)
        layout.secondary = chat

        func location(_ kind: TerminalSession.Kind = .codex, live: Bool = true) -> SessionChatView.StartupInput? {
            SessionChatView.StartupInput.location(session: session(kind), live: live, status: nil,
                                                  terminalVisible: layout.showsOtherMode(of: chat),
                                                  terminalAlreadyShown: false, hasDraft: false)
        }

        XCTAssertEqual(location(), .inTerminalPane)
        layout.expanded = chat
        XCTAssertEqual(location(), .inWorkchat, "the zero-width terminal has been detached")
        layout.expanded = nil
        layout.primary = .session(2)
        XCTAssertEqual(location(), .inWorkchat, "another session owns that terminal")
        XCTAssertNil(location(live: false), "the host exited")
        XCTAssertEqual(location(), .inWorkchat, "a restarted run with no hook gets its own terminal")
        XCTAssertNil(location(.claude))
        XCTAssertNil(location(.shell))
    }

    private func event(_ type: String = "task") -> SessionFeedEntry {
        SessionFeedEntry(id: "e1", kind: "event", text: "Body of the notice", title: "Background task finished",
                         eventType: type)
    }

    /// ⌥↓ re-reads the snapshot when the key goes down: one that went stale
    /// since the last render leaves the list's state alone and the key to the caret.
    func testOptionDownToggleChecksTheSnapshotAtKeyDown() {
        let memory = WorkchatPaneMemory()
        let observed = Date(timeIntervalSince1970: 1_800_000_000)
        let live = SessionFeedLive(observedAt: observed, conversation: "c", turnActive: true,
                                   steps: [SessionLiveAction(id: "t1", tool: "Read", summary: "a.go", startedAt: observed - 3)])
        var now = observed + 1
        let toggle = {
            SessionChatView.toggleSteps(memory: memory, pane: "session-1") {
                WorkchatLivePresentation.stepsSlot(snapshot: LiveWorkSnapshot(live), error: nil, working: true, now: now)
            }
        }
        XCTAssertTrue(toggle(), "a fresh list toggles")
        XCTAssertTrue(memory.stepsOpen("session-1"), "closed by default: the toggle opens it")
        now = observed + WorkchatLivePresentation.staleAfter
        XCTAssertFalse(toggle(), "stale now: the key moves the caret")
        XCTAssertTrue(memory.stepsOpen("session-1"), "the hidden list's state is untouched")
    }

    func testRowEqualityIgnoresClosures() {
        let entry = SessionFeedEntry(id: "a1", kind: "agent", text: "Hello **there**")
        let blocks = MarkdownDocument.parse(entry.text)
        var toggled = 0
        let lhs = SessionChatRow(entry: entry, blocks: blocks) { toggled += 1 }
        let rhs = SessionChatRow(entry: entry, blocks: blocks) { toggled += 2 }
        XCTAssertEqual(lhs, rhs)

        var changed = entry
        changed.text = "Hello there, more"
        XCTAssertNotEqual(lhs, SessionChatRow(entry: changed, blocks: blocks))
        XCTAssertNotEqual(lhs, SessionChatRow(entry: entry, blocks: MarkdownDocument.parse("Other")))
        XCTAssertNotEqual(SessionChatRow(entry: event(), blocks: []),
                          SessionChatRow(entry: event(), blocks: [], expanded: true))
    }

    /// Open output reads the row's own conversation in the project the feed read it from (a worktree's for an older
    /// conversation); a row without one (a subagent's run) takes the parent's; an unlisted one has no project.
    func testOutputSourceIsTheRowsConversationAndItsProject() {
        var feed = WorkchatFeed(entries: [], markdown: SessionFeedMarkdownCache(), expandedEvents: []) { _ in }
        feed.transcriptDirs = ["c1": "/p/-repo", "c2": "/p/-repo-wt"]
        let older = SessionFeedEntry(id: "t1", kind: "event", conversation: "c2")
        XCTAssertTrue(feed.outputSource(older) == ("c2", "/p/-repo-wt"))
        XCTAssertTrue(feed.outputSource(SessionFeedEntry(id: "t2", kind: "event", conversation: "c3")) == ("c3", nil))
        let inSubagent = SessionFeedEntry(id: "t3", kind: "event")
        XCTAssertTrue(feed.outputSource(inSubagent) == (nil, nil))
        feed.parentConversation = "c1"
        XCTAssertTrue(feed.outputSource(inSubagent) == ("c1", "/p/-repo"))
        XCTAssertTrue(feed.outputSource(older) == ("c2", "/p/-repo-wt"), "a row's own conversation wins")
    }

    /// #3459: the entries come before the session's state; until it is read the feed is told the turn is unknown,
    /// so its reading place keeps no end over a reply that may be half written.
    func testTheFeedKnowsNoTurnBeforeTheStateIsRead() {
        var feed = WorkchatFeed(entries: [], markdown: SessionFeedMarkdownCache(), expandedEvents: []) { _ in }
        XCTAssertTrue(feed.context().isTurnKnown)
        feed.isTurnKnown = false
        XCTAssertFalse(feed.context().isTurnKnown)
        XCTAssertFalse(feed.context().isTurnRunning, "no Thinking… for a turn nobody knows of")
    }

    /// Unknown only before the first read of the states: after it a session with no status has no turn (#3459).
    func testATurnIsKnownOnceTheStatesWereRead() {
        XCTAssertFalse(SessionChatView.isTurnKnown(status: nil, statesRead: false))
        XCTAssertTrue(SessionChatView.isTurnKnown(status: nil, statesRead: true))
    }

    func testEventRowCollapsedByDefault() throws {
        let entry = event()
        let blocks = MarkdownDocument.parse(entry.text)
        let collapsed = SessionChatRow(entry: entry, blocks: blocks)
        XCTAssertNoThrow(try collapsed.inspect().find(text: "Background task finished"))
        XCTAssertThrowsError(try collapsed.inspect().find(text: "Body of the notice"))

        let expanded = SessionChatRow(entry: entry, blocks: blocks, expanded: true)
        XCTAssertNoThrow(try expanded.inspect().find(text: "Body of the notice"))
    }

    func testEventRowClickToggles() throws {
        var toggled = 0
        let row = SessionChatRow(entry: event(), blocks: []) { toggled += 1 }
        try row.inspect().find(ViewType.Button.self).tap()
        XCTAssertEqual(toggled, 1)
    }

    func testEventIconByType() throws {
        XCTAssertNoThrow(try SessionChatRow(entry: event("task"), blocks: []).inspect().find(ViewType.Image.self) {
            try $0.actualImage().name() == "gearshape"
        })
        XCTAssertNoThrow(try SessionChatRow(entry: event("teammate"), blocks: []).inspect().find(ViewType.Image.self) {
            try $0.actualImage().name() == "envelope"
        })
    }

    func testOwnerTextKeepsLineBreaksAgentTextDoesNot() {
        XCTAssertTrue(SessionChatRow.lineBreaks(forKind: "owner"))
        XCTAssertTrue(SessionChatRow.lineBreaks(forKind: "ask_answer"))
        XCTAssertTrue(SessionChatRow.lineBreaks(forKind: "watchtower"))
        XCTAssertFalse(SessionChatRow.lineBreaks(forKind: "agent"))
        XCTAssertFalse(SessionChatRow.lineBreaks(forKind: "event"))
    }

    /// The agent's text is ChatUI's answer row (unified chat T12): its Markdown is the finished answer's text run.
    func testAgentRowRendersMarkdownBlocks() throws {
        let entry = SessionFeedEntry(id: "a2", kind: "agent", text: "# Title\n\nPlain words")
        let message = try XCTUnwrap(WorkchatFeedAdapter.messages([entry]).first)
        let row = ChatUI.ChatMessageRow(message: message, parts: ChatMessageParts.parts(for: message),
                                        context: ChatPartContext(message: message), rowActions: ChatRowActions(),
                                        isTurnRunning: false)
        XCTAssertNoThrow(try row.inspect().find(NativeMarkdownView.self))
    }

    /// A question card in the agent's text is answered as the owner's next line while the session takes lines and
    /// the agent waits; with no line to send (a subagent's run) or while the agent works it shows read-only, its
    /// questions still in view. An artifact card opens the viewer (unified chat T12, review I2).
    func testWorkchatQuestionAndArtifactCardsAct() throws {
        let text = """
        Two readings.
        :::artifact key="plan" kind="document" title="Rollout plan"
        # Plan
        :::
        ```watchtower-question
        {"questions":[{"id":"q","question":"Ship it?","options":[{"label":"Yes"},{"label":"No"}]}]}
        ```
        """
        let entries = [SessionFeedEntry(id: "a", kind: "agent", text: text)]
        var sent: [String] = []
        var opened: [String] = []
        var feed = WorkchatFeed(entries: entries, markdown: SessionFeedMarkdownCache(), expandedEvents: []) { _ in }
        feed.onAnswer = { sent.append($0) }
        feed.onOpenArtifact = { opened.append($0.key) }
        let rows = try ChatFeedRows(messages: feed.messages, context: feed.context()).inspect()
        XCTAssertNoThrow(try rows.find(button: QuestionPartView.sendLabel), "answerable: the session takes lines")
        try rows.find(ViewType.Button.self) { (try? $0.find(text: "Rollout plan")) != nil }.tap()
        XCTAssertEqual(opened, ["plan"])
        feed.context().partActions.sendFixedText("Ship it?\n- Yes")
        XCTAssertEqual(sent, ["Ship it?\n- Yes"])

        feed.answerPending = true
        XCTAssertThrowsError(try ChatFeedRows(messages: feed.messages, context: feed.context()).inspect()
            .find(button: QuestionPartView.sendLabel), "an answer on its way: no second answer (review n1)")
        feed.answerPending = false

        feed.isWorking = true
        XCTAssertThrowsError(try ChatFeedRows(messages: feed.messages, context: feed.context()).inspect()
            .find(button: QuestionPartView.sendLabel), "not while the agent works")
        feed.isWorking = false
        feed.onAnswer = nil
        let readOnly = try ChatFeedRows(messages: feed.messages, context: feed.context()).inspect()
        XCTAssertThrowsError(try readOnly.find(button: QuestionPartView.sendLabel))
        XCTAssertNoThrow(try readOnly.find(text: "Yes"), "the questions stay readable")
    }

    /// Spec 2026-11-24-workchat-polish §2 (C2): the Workchat colours the agent's text and hands its clicks and path
    /// lookups to the screen; the AI chat's context leaves the flag off.
    func testWorkchatFeedHighlightsTheAgentsTextAndTheAIChatDoesNot() throws {
        var feed = WorkchatFeed(entries: [SessionFeedEntry(id: "a", kind: "agent", text: "#12")],
                                markdown: SessionFeedMarkdownCache(), expandedEvents: []) { _ in }
        var opened: [AgentTextHighlights.Span] = []
        feed.highlighting = AgentTextHighlighting(resolvesPath: { path, _ in path == "a/b.go" },
                                                  openHighlight: { span, _ in opened.append(span) })
        let context = feed.context()
        let highlighting = try XCTUnwrap(context.agentTextHighlighting)
        let span = AgentTextHighlights.spans(inPlain: "#12")[0]
        highlighting.openHighlight?(span, 1)
        XCTAssertEqual(opened, [span])
        XCTAssertEqual(highlighting.resolvesPath?("a/b.go", 1), true)
        XCTAssertEqual(highlighting.resolvesPath?("c.go", 1), false)

        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let chat = ChatViewModel(client: RecordingChatClient(), dbPool: pool, provider: .claude, cliRunner: FakeCLIRunner())
        XCTAssertNil(chat.conversation.feedContext(composer: chat.composer, partActions: ChatPartActions())
            .agentTextHighlighting)
    }

    /// Final review A2: the Workchat colours the agent's text with no setup — a feed that sets no handlers still
    /// highlights (colour only, no path), so the colours never switch off silently; the AI chat stays plain.
    func testAWorkchatFeedHighlightsWithoutSetup() {
        let feed = WorkchatFeed(entries: [SessionFeedEntry(id: "a", kind: "agent", text: "#12")],
                                markdown: SessionFeedMarkdownCache(), expandedEvents: []) { _ in }
        let highlighting = feed.context().agentTextHighlighting
        XCTAssertNotNil(highlighting)
        XCTAssertNil(highlighting?.resolvesPath)
        XCTAssertNil(highlighting?.openHighlight)
        XCTAssertNil(ChatFeedContext().agentTextHighlighting, "the AI chat's default stays plain")
    }

    private func span(_ text: String, _ kind: AgentTextHighlights.Kind) -> AgentTextHighlights.Span {
        AgentTextHighlights.Span(range: text.startIndex..<text.endIndex, kind: kind, text: text)
    }

    /// A ref shows the target, a hash or a command is copied, a path opens only once its lookup found it — for that
    /// message — and a click looks it up afresh (review rounds 1–2).
    func testWorkchatHighlightActionsAndTheClickLookup() async {
        let highlights = WorkchatHighlights()
        let onDisk = LockedLog()
        onDisk.append("a/b.go")
        highlights.lookUp = { path, _, _ in onDisk.contains(path) ? path : nil }
        let root = CodeRoot(workbenchID: 1, worktree: URL(fileURLWithPath: "/tmp/wt-a"))
        func action(
            _ text: String, _ kind: AgentTextHighlights.Kind, message: Int64 = 1, root: CodeRoot? = root
        ) async -> WorkchatHighlights.Action {
            await highlights.action(for: span(text, kind), messageID: message, root: root, index: .none)
        }
        let got1 = await action("#2188", .ref(2188))
        XCTAssertEqual(got1, .showTarget(2188))
        let got2 = await action("67a59755a", .hash)
        XCTAssertEqual(got2, .copy("67a59755a"))
        let got3 = await action("make test", .command)
        XCTAssertEqual(got3, .copy("make test"))
        for (text, kind) in [("ask #990", AgentTextHighlights.Kind.ask(990)), ("PR #12", .pullRequest(12)),
                             ("2026-11-16", .time)] {
            let got = await action(text, kind)
            XCTAssertEqual(got, .nothing, "colour-only \(text) opens nothing")
        }
        let got4 = await action("a/b.go", .path)
        XCTAssertEqual(got4, .nothing, "not looked up yet")

        XCTAssertFalse(highlights.resolves("a/b.go", messageID: 1, root: root, epoch: 0, revision: 0, indexFiles: []))
        await highlights.lookupsFinished()
        XCTAssertTrue(highlights.resolves("a/b.go", messageID: 1, root: root, epoch: 0, revision: 0, indexFiles: []))
        let got5 = await action("a/b.go", .path)
        XCTAssertEqual(got5, .openFile("a/b.go", root))
        let got6 = await action("a/b.go", .path, message: 2)
        XCTAssertEqual(got6, .nothing, "keyed by message: no stale entry")
        let got7 = await action("a/b.go", .path, root: nil)
        XCTAssertEqual(got7, .nothing)
        onDisk.remove("a/b.go")
        let got8 = await action("a/b.go", .path)
        XCTAssertEqual(got8, .nothing, "deleted since")
        XCTAssertFalse(highlights.resolves("a/b.go", messageID: 1, root: root, epoch: 0, revision: 0, indexFiles: []))
        XCTAssertEqual(WorkchatHighlights.copiedNotice("67a59755a"), "Copied 67a59755a")
    }

    /// Answers are kept per message and per ask: the same ask is not looked up twice, a newer epoch or index
    /// revision looks again — a miss can become a hit, a bare name's hit a miss once it is ambiguous.
    func testWorkchatPathAnswersFollowTheDialogAndTheIndex() async {
        let highlights = WorkchatHighlights()
        let lookups = LockedLog()
        let created = LockedLog()
        highlights.lookUp = { path, _, files in
            lookups.append(path)
            return path.contains("/") ? (created.contains(path) ? path : nil)
                : WorkchatHighlights.uniqueBaseName(path, in: files)
        }
        let root = CodeRoot(workbenchID: 1, worktree: URL(fileURLWithPath: "/tmp/wt-a"))
        func resolves(_ path: String, message: Int64 = 1, epoch: Int, revision: Int, files: [String] = []) -> Bool {
            highlights.resolves(path, messageID: message, root: root, epoch: epoch, revision: revision, indexFiles: files)
        }
        XCTAssertFalse(resolves("docs/x.md", epoch: 5, revision: 0))
        await highlights.lookupsFinished()
        XCTAssertFalse(resolves("docs/x.md", epoch: 5, revision: 0))
        await highlights.lookupsFinished()
        XCTAssertEqual(lookups.values, ["docs/x.md"], "one lookup per ask")
        created.append("docs/x.md")
        XCTAssertFalse(resolves("docs/x.md", epoch: 6, revision: 0), "a new entry asks again")
        await highlights.lookupsFinished()
        XCTAssertTrue(resolves("docs/x.md", epoch: 6, revision: 0))

        let one = ["Sources/A/Transport.swift"]
        XCTAssertFalse(resolves("Transport.swift", epoch: 6, revision: 1, files: one))
        await highlights.lookupsFinished()
        XCTAssertTrue(resolves("Transport.swift", epoch: 6, revision: 1, files: one))
        let two = one + ["Sources/B/Transport.swift"]
        XCTAssertTrue(resolves("Transport.swift", epoch: 6, revision: 2, files: two), "the old answer stands meanwhile")
        await highlights.lookupsFinished()
        XCTAssertFalse(resolves("Transport.swift", epoch: 6, revision: 2, files: two), "ambiguous now: plain")
        let click = await highlights.action(for: span("Transport.swift", .path), messageID: 1, root: root,
                                            index: .init(files: { two }, revision: { 2 }))
        XCTAssertEqual(click, .nothing)
    }

    /// A newer ask while a lookup runs is not dropped: the lookup runs again for it.
    func testWorkchatSupersededLookupRunsAgain() async {
        let highlights = WorkchatHighlights()
        let lookups = LockedLog()
        highlights.lookUp = { path, _, files in
            lookups.append(path)
            return WorkchatHighlights.uniqueBaseName(path, in: files)
        }
        let root = CodeRoot(workbenchID: 1, worktree: URL(fileURLWithPath: "/tmp/wt-a"))
        XCTAssertFalse(highlights.resolves("T.swift", messageID: 1, root: root, epoch: 0, revision: 0, indexFiles: []))
        XCTAssertFalse(highlights.resolves("T.swift", messageID: 1, root: root, epoch: 0, revision: 1,
                                           indexFiles: ["S/T.swift"]), "asked while the first still runs")
        await highlights.lookupsFinished()
        XCTAssertEqual(lookups.values.count, 2)
        XCTAssertTrue(highlights.resolves("T.swift", messageID: 1, root: root, epoch: 0, revision: 1,
                                          indexFiles: ["S/T.swift"]))
    }

    /// A click's lookup reads a snapshot of the index: a duplicate that joins while it runs (the index revision
    /// moves) makes it look again, so the stale hit never opens (review round 3).
    func testAClickLooksAgainWhenTheIndexChangesUnderItsLookup() async {
        let highlights = WorkchatHighlights()
        let root = CodeRoot(workbenchID: 1, worktree: URL(fileURLWithPath: "/tmp/wt-a"))
        let one = ["Sources/A/Transport.swift"]
        let two = one + ["Sources/B/Transport.swift"]
        let state = LockedLog()
        highlights.lookUp = { path, _, files in
            // The duplicate joins the index while the first click lookup runs.
            if files == one, state.contains("asked") { state.append("joined") }
            state.append("asked")
            return WorkchatHighlights.uniqueBaseName(path, in: files)
        }
        XCTAssertFalse(highlights.resolves("Transport.swift", messageID: 1, root: root, epoch: 0, revision: 1,
                                           indexFiles: one))
        await highlights.lookupsFinished()
        XCTAssertTrue(highlights.resolves("Transport.swift", messageID: 1, root: root, epoch: 0, revision: 1,
                                          indexFiles: one))
        let index = WorkchatHighlights.IndexView(
            files: { state.contains("joined") ? two : one },
            revision: { state.contains("joined") ? 2 : 1 }
        )
        let click = await highlights.action(for: span("Transport.swift", .path), messageID: 1, root: root, index: index)
        XCTAssertEqual(click, .nothing, "the stale unique hit does not open")
        XCTAssertEqual(state.values.filter { $0 == "asked" }.count, 3, "the resolve, the stale click lookup, the retry")
    }

    /// A click's miss lands only over the answer it read: a newer hit that landed meanwhile stands. The click's
    /// lookup is held on a continuation the test resumes — no thread is blocked, nothing polls.
    func testALateClickMissLeavesANewerAnswer() async {
        let highlights = WorkchatHighlights()
        let root = CodeRoot(workbenchID: 1, worktree: URL(fileURLWithPath: "/tmp/wt-a"))
        let held = HeldLookup()
        highlights.lookUp = { path, _, files in
            if files == ["GATE"] { return await held.hold() }
            return WorkchatHighlights.uniqueBaseName(path, in: files)
        }
        XCTAssertFalse(highlights.resolves("T.swift", messageID: 1, root: root, epoch: 0, revision: 0,
                                           indexFiles: ["S/T.swift"]))
        await highlights.lookupsFinished()
        let click = Task {
            await highlights.action(for: span("T.swift", .path), messageID: 1, root: root,
                                    index: .init(files: { ["GATE"] }, revision: { 0 }))
        }
        await held.untilStarted()
        XCTAssertTrue(highlights.resolves("T.swift", messageID: 1, root: root, epoch: 1, revision: 0,
                                          indexFiles: ["S/T.swift"]))
        await highlights.lookupsFinished()
        held.resume(with: nil)
        let clicked = await click.value
        XCTAssertEqual(clicked, .nothing)
        XCTAssertTrue(highlights.resolves("T.swift", messageID: 1, root: root, epoch: 1, revision: 0,
                                          indexFiles: ["S/T.swift"]), "the newer hit stands")
    }

    /// A path with a `/` never reads the index: index changes during its click lookup never make it stale (round 4).
    func testAnExplicitPathClickIgnoresIndexChanges() async {
        let highlights = WorkchatHighlights()
        let root = CodeRoot(workbenchID: 1, worktree: URL(fileURLWithPath: "/tmp/wt-a"))
        highlights.lookUp = { path, _, _ in path }
        _ = highlights.resolves("a/b.go", messageID: 1, root: root, epoch: 0, revision: 0, indexFiles: [])
        await highlights.lookupsFinished()
        var revision = 0
        let index = WorkchatHighlights.IndexView(files: { ["x"] }, revision: {
            revision += 1
            return revision
        })
        let click = await highlights.action(for: span("a/b.go", .path), messageID: 1, root: root, index: index)
        XCTAssertEqual(click, .openFile("a/b.go", root))
        XCTAssertEqual(revision, 0, "the index is never read")
    }

    /// A click whose chat leaves (or whose root changes) while its lookup runs does nothing when it lands. The
    /// cancel comes from the index read the click makes right after its lookup — deterministic, no waiting.
    func testACancelledClickNeverActs() async {
        let highlights = WorkchatHighlights()
        let root = CodeRoot(workbenchID: 1, worktree: URL(fileURLWithPath: "/tmp/wt-a"))
        highlights.lookUp = { path, _, files in WorkchatHighlights.uniqueBaseName(path, in: files) }
        _ = highlights.resolves("T.swift", messageID: 1, root: root, epoch: 0, revision: 0, indexFiles: ["S/T.swift"])
        await highlights.lookupsFinished()
        var performed: [WorkchatHighlights.Action] = []
        var reads = 0
        let leaving = WorkchatHighlights.IndexView(files: { ["S/T.swift"] }, revision: {
            reads += 1
            if reads == 2 { highlights.cancelPendingClick() } // the chat leaves as the lookup lands
            return 0
        })
        highlights.click(span("T.swift", .path), messageID: 1, root: root, index: leaving) { performed.append($0) }
        let first = highlights.pendingClickTask
        await first?.value
        XCTAssertEqual(reads, 2)
        XCTAssertEqual(performed, [], "the chat left: nothing opens")

        highlights.click(span("T.swift", .path), messageID: 1, root: root,
                         index: .init(files: { ["S/T.swift"] }, revision: { 0 })) { performed.append($0) }
        await highlights.clickFinished()
        XCTAssertEqual(performed, [.openFile("S/T.swift", root)], "a click left alone acts")
    }

    /// The live lookup: a relative or absolute in-root path by itself, a bare name only on a unique index hit.
    func testWorkchatPathLookupOnDisk() throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("wc-hl-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }
        for file in ["internal/a.go", "Sources/One/Transport.swift", "Sources/One/Dup.swift", "Sources/Two/Dup.swift"] {
            let url = folder.appendingPathComponent(file)
            try FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
            try "x".write(to: url, atomically: true, encoding: .utf8)
        }
        let root = CodeRoot(workbenchID: 1, worktree: folder)
        let index = ["internal/a.go", "Sources/One/Transport.swift", "Sources/One/Dup.swift", "Sources/Two/Dup.swift"]
        XCTAssertEqual(WorkchatHighlights.file("internal/a.go", in: root, indexFiles: []), "internal/a.go")
        XCTAssertEqual(WorkchatHighlights.file(folder.path + "/internal/a.go", in: root, indexFiles: []), "internal/a.go")
        XCTAssertNil(WorkchatHighlights.file("/elsewhere/internal/a.go", in: root, indexFiles: []))
        XCTAssertNil(WorkchatHighlights.file("internal", in: root, indexFiles: index), "a folder is no file")
        XCTAssertEqual(WorkchatHighlights.file("Transport.swift", in: root, indexFiles: index), "Sources/One/Transport.swift")
        XCTAssertNil(WorkchatHighlights.file("Dup.swift", in: root, indexFiles: index), "ambiguous: plain")
        XCTAssertNil(WorkchatHighlights.file("Missing.swift", in: root, indexFiles: index))
    }

    /// "Load earlier" while reading older text keeps the top entry in view and pins the window; back at the newest
    /// entries the pin goes and the window ends at the newest entry again (review M1).
    func testWorkchatWindowPinsWhileReadingAndLetsGoWhenFollowing() {
        let entries = (0..<300).map { SessionFeedEntry(id: "e\($0)", kind: "agent", text: "\($0)") }
        var window = SessionFeedWindow(step: 100)
        XCTAssertEqual(window.range(total: 300), 200..<300)
        XCTAssertNil(window.loadEarlier(entries: entries), "a following window just grows")
        XCTAssertEqual(window.range(total: 300), 100..<300)

        XCTAssertFalse(window.followingChanged(false, total: 300))
        XCTAssertEqual(window.loadEarlier(entries: entries), WorkchatFeedAdapter.messageID("e100"), "keep the old top")
        XCTAssertEqual(window.range(total: 310), 0..<310, "pinned: new entries add to what is read")

        XCTAssertTrue(window.followingChanged(true, total: 310), "the anchor can go")
        XCTAssertEqual(window.range(total: 310), 10..<310, "the pin is released: the newest entries again")
    }

    /// Workchat's `system` lines are the Mac's own rows: Watchtower's line on the owner's side marked "via
    /// Watchtower", a notice that unfolds; the owner's line is ChatUI's with its time and the ask it answered as the
    /// caption. A subagent marker draws nothing (#2065): agents live in the 👥 list.
    func testWorkchatFeedDrawsSystemLinesAndCaptions() throws {
        let at = Date(timeIntervalSince1970: 1_700_000_000)
        let subagent = SessionFeedSubagent(toolUseID: "tu1", type: "Explore", description: "Map the repo", status: "running")
        let entries = [
            SessionFeedEntry(id: "w", kind: "watchtower", at: at, text: "Rebase on main"),
            SessionFeedEntry(id: "s", kind: "subagent", subagent: subagent),
            SessionFeedEntry(id: "e", kind: "event", text: "Body", title: "Task finished", eventType: "task"),
            SessionFeedEntry(id: "a", kind: "ask_answer", at: at, text: "Yes", askID: 12, title: "Ship it?")
        ]
        var toggled: [String] = []
        let feed = WorkchatFeed(entries: entries, markdown: SessionFeedMarkdownCache(), expandedEvents: []) {
            toggled.append($0)
        }
        let context = feed.context()
        let messages = feed.messages
        let systemRow = try XCTUnwrap(context.systemRow)

        XCTAssertEqual(messages.count, 3, "no row for the subagent marker")
        XCTAssertNoThrow(try systemRow(messages[0]).inspect().find(text: "via Watchtower"))
        XCTAssertNoThrow(try systemRow(messages[0]).inspect().find(text: "Rebase on main"))
        try systemRow(messages[1]).inspect().find(ViewType.Button.self).tap()
        XCTAssertEqual(toggled, ["e"])
        XCTAssertEqual(messages[2].role, "user")
        XCTAssertNoThrow(try XCTUnwrap(context.captionView?(messages[2])).inspect().find(text: "via Watchtower"))
        XCTAssertNoThrow(try XCTUnwrap(context.ownerHeader?(messages[2])).inspect().find(text: "Ask #12"))
        XCTAssertNoThrow(try XCTUnwrap(context.ownerHeader?(messages[2])).inspect().find(text: "Ship it?"))
        XCTAssertFalse(context.rowActions.allowsCopy, "Workchat's lines carry no Copy, as before")
        XCTAssertFalse(context.rowActions.allowsEdit)
        XCTAssertFalse(context.rowActions.allowsRegenerate)
    }

    // MARK: Tail paging (#2065 Task 8)

    func testMarkerOnlyTailWithEarlierPageShowsTheFeed() {
        XCTAssertFalse(SessionChatView.showsEmptyState(dialogEmpty: true, nothingPending: true, hasEarlierPage: true),
                       "a tail of subagent markers alone still pages in earlier messages")
        XCTAssertTrue(SessionChatView.showsEmptyState(dialogEmpty: true, nothingPending: true, hasEarlierPage: false))
        XCTAssertFalse(SessionChatView.showsEmptyState(dialogEmpty: false, nothingPending: true, hasEarlierPage: false))
    }

    func testLoadingRowFollowsTheWindowAndTheEarlierPage() {
        XCTAssertTrue(SessionChatView.hasEarlier(windowHasEarlier: true, hasEarlierPage: false, pageFailed: false))
        XCTAssertTrue(SessionChatView.hasEarlier(windowHasEarlier: false, hasEarlierPage: true, pageFailed: false))
        XCTAssertFalse(SessionChatView.hasEarlier(windowHasEarlier: false, hasEarlierPage: true, pageFailed: true),
                       "a failed page waits for Retry, never a layout pass")
        XCTAssertFalse(SessionChatView.hasEarlier(windowHasEarlier: false, hasEarlierPage: false, pageFailed: false))
    }

    /// Fix round 2 G2 (#3458): a kept failure of the store's page stops the layout from asking that page again, not from
    /// widening the window over entries already held; the row turns into the button once those are shown.
    func testAKeptPageFailureStillLetsTheTopWidenOverHeldEntries() {
        XCTAssertFalse(SessionChatView.earlierPageFailed(windowHasEarlier: true, hasEarlierPage: true, pageError: true),
                       "held entries are widened over by scrolling, with no read")
        XCTAssertTrue(SessionChatView.earlierPageFailed(windowHasEarlier: false, hasEarlierPage: true, pageError: true),
                      "past the held entries the row is the reader's button")
        XCTAssertFalse(SessionChatView.earlierPageFailed(windowHasEarlier: false, hasEarlierPage: true, pageError: false))
        XCTAssertFalse(SessionChatView.earlierPageFailed(windowHasEarlier: false, hasEarlierPage: false, pageError: true))
    }

    /// Answers `session-feed` reads from `pages` in order (`{}` past the end).
    private final class PageRunner: CLIRunnerProtocol, @unchecked Sendable {
        private let lock = NSLock()
        private var pages: [Result<String, Error>]
        private(set) var calls: [[String]] = []
        init(_ pages: [Result<String, Error>]) { self.pages = pages }
        func run(args: [String]) async throws -> Data {
            let next: Result<String, Error> = lock.withLock {
                calls.append(args)
                return pages.isEmpty ? .success("{}") : pages.removeFirst()
            }
            return Data(try next.get().utf8)
        }
    }

    private func page(_ entries: [String], before: String?) -> Result<String, Error> {
        let key = before.map { #","before":"\#($0)""# } ?? ""
        return .success(#"{"session_id":7,"cursor":"c1","entries":[\#(entries.joined(separator: ","))],"subagents":[]\#(key)}"#)
    }

    private func agent(_ id: String) -> String {
        #"{"id":"\#(id)","kind":"agent","at":"2026-10-16T10:00:00Z","text":"t","conversation":"main"}"#
    }

    private func marker(_ id: String) -> String {
        #"{"id":"\#(id)","kind":"subagent","at":"2026-10-16T10:00:00Z","text":"","conversation":"main","#
            + #""subagent":{"tool_use_id":"\#(id)","agent_id":"a","type":"general","description":"d","status":"finished"}}"#
    }

    func testLoadingTextAndRetryTitle() {
        XCTAssertEqual(SessionChatPresentation.loadingText, "Reading the session…")
        XCTAssertEqual(SessionChatPresentation.retryTitle, "Retry")
    }

    func testErrorStrings() {
        XCTAssertEqual(SessionChatPresentation.errorTitle, "Couldn’t read the session feed")
        XCTAssertEqual(SessionChatPresentation.errorDetail("  The session host did not answer. "), "The session host did not answer.")
        XCTAssertNil(SessionChatPresentation.errorDetail(nil))
        XCTAssertNil(SessionChatPresentation.errorDetail("  "))
    }

    /// The spinner shows until the first feed read; a turn ending (`clearActivity`) must not bring it back.
    func testLoadingStaysOffAfterClearActivity() async {
        let runner = PageRunner([page([agent("e90")], before: nil)])
        let store = SessionFeedStore(sessionID: 7, runner: runner)
        XCTAssertTrue(SessionChatView.showsLoading(feedLoaded: store.feedLoaded, error: store.error, runnerMissing: false))
        await store.refresh()
        XCTAssertFalse(SessionChatView.showsLoading(feedLoaded: store.feedLoaded, error: store.error, runnerMissing: false))
        store.clearActivity()
        XCTAssertFalse(store.liveLoaded)
        XCTAssertFalse(SessionChatView.showsLoading(feedLoaded: store.feedLoaded, error: store.error, runnerMissing: false))
        XCTAssertFalse(SessionChatView.showsLoading(feedLoaded: false, error: "boom", runnerMissing: false))
    }

    func testPermanentRefusalLeavesNoDeadRetry() async {
        let runner = PageRunner([
            page([agent("e90")], before: "e90"),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: #"Error: before id "e90" is ambiguous (2 entries)"#))
        ])
        let store = SessionFeedStore(sessionID: 7, runner: runner)
        await store.refresh()
        let added = await SessionChatView.pageEarlier(store: store, retry: false)
        XCTAssertEqual(added, .stopped)
        XCTAssertNil(store.earlierPageError, "no error bar, so no Retry that could never succeed")
        XCTAssertFalse(SessionChatView.hasEarlier(windowHasEarlier: false, hasEarlierPage: store.hasEarlierPage,
                                                  pageFailed: store.earlierPageError != nil))
        _ = await SessionChatView.pageEarlier(store: store, retry: true)
        XCTAssertEqual(runner.calls.count, 2, "paging ended: nothing more is read")
    }

    func testTransientPageFailureRetriesThroughTheBar() async {
        let runner = PageRunner([
            page([agent("e90")], before: "e90"),
            .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "boom")),
            page([agent("e89")], before: nil)
        ])
        let store = SessionFeedStore(sessionID: 7, runner: runner)
        await store.refresh()
        _ = await SessionChatView.pageEarlier(store: store, retry: false)
        XCTAssertNotNil(store.earlierPageError)
        _ = await SessionChatView.pageEarlier(store: store, retry: false)
        XCTAssertEqual(runner.calls.count, 2, "no automatic retry after a failure")
        let added = await SessionChatView.pageEarlier(store: store, retry: true)
        XCTAssertEqual(added, .added)
        XCTAssertNil(store.earlierPageError)
        XCTAssertEqual(store.entries.first?.id, "e89")
    }

    func testMarkerOnlyPagesKeepPaging() async {
        let runner = PageRunner([
            page([agent("e90")], before: "e90"),
            page([marker("m1"), marker("m2")], before: "m1"),
            page([agent("e90")], before: "e80"), // nothing new, but before moves on
            page([agent("e70"), marker("m0")], before: "e70")
        ])
        let store = SessionFeedStore(sessionID: 7, runner: runner)
        await store.refresh()
        let added = await SessionChatView.pageEarlier(store: store, retry: false)
        XCTAssertEqual(added, .added)
        XCTAssertEqual(runner.calls.count, 4, "pages without a dialog entry are read on until one adds one")
        XCTAssertEqual(WorkchatFeedAdapter.dialog(store.entries).map(\.id), ["e70", "e90"])
        XCTAssertTrue(store.hasEarlierPage)
    }

    func testPagesWithoutDialogStopAtTheCap() async {
        let pages = (0...SessionChatView.maxPagesWithoutDialog).map { page([marker("m\($0)")], before: "m\($0)") }
        let runner = PageRunner([page([agent("e90")], before: "e90")] + pages)
        let store = SessionFeedStore(sessionID: 7, runner: runner)
        await store.refresh()
        let added = await SessionChatView.pageEarlier(store: store, retry: false)
        XCTAssertEqual(added, .stalled, "the next batch waits for the owner")
        XCTAssertEqual(runner.calls.count, 1 + SessionChatView.maxPagesWithoutDialog)
    }

    /// The batch stops before the next page once the pane is off screen (the poll's gate), and leaves the
    /// "Load earlier messages" button to go on (final fix).
    func testPagingStopsOffScreen() async {
        let pages = (0...SessionChatView.maxPagesWithoutDialog).map { page([marker("m\($0)")], before: "m\($0)") }
        let runner = PageRunner([page([agent("e90")], before: "e90")] + pages)
        let store = SessionFeedStore(sessionID: 7, runner: runner)
        await store.refresh()
        var checks = 0
        let added = await SessionChatView.pageEarlier(store: store, retry: false) {
            checks += 1
            return checks <= 2
        }
        XCTAssertEqual(added, .stalled)
        XCTAssertEqual(runner.calls.count, 1 + 2, "two pages, then the window went off screen")
        let offScreen = await SessionChatView.pageEarlier(store: store, retry: false) { false }
        XCTAssertEqual(offScreen, .stalled)
        XCTAssertEqual(runner.calls.count, 3, "nothing read off screen")
    }

    /// Answers each read by its arguments (`respond`), so the order in which
    /// the poll and the pages reach the CLI does not matter; holds the read
    /// `holds` picks until `open()`, and `reached` yields once it started.
    /// `onCall` runs with the call count on every call.
    private final class GatedRunner: CLIRunnerProtocol, @unchecked Sendable {
        private let lock = NSLock()
        private let respond: ([String]) -> Result<String, Error>
        private let holds: ([String]) -> Bool
        private var gate: CheckedContinuation<Void, Never>?
        private var recorded: [[String]] = []
        var calls: [[String]] { lock.withLock { recorded } }
        var onCall: (Int) -> Void = { _ in }
        let reached: AsyncStream<Void>
        private let reachedSink: AsyncStream<Void>.Continuation

        init(holds: @escaping ([String]) -> Bool = { _ in false }, respond: @escaping ([String]) -> Result<String, Error>) {
            self.respond = respond
            self.holds = holds
            (reached, reachedSink) = AsyncStream.makeStream()
        }

        func open() { lock.withLock { gate }?.resume() }

        func run(args: [String]) async throws -> Data {
            let n = lock.withLock {
                recorded.append(args)
                return recorded.count
            }
            onCall(n)
            if holds(args) {
                await withCheckedContinuation { c in
                    lock.withLock { gate = c }
                    reachedSink.yield()
                }
            }
            return Data(try respond(args).get().utf8)
        }
    }

    private static func before(_ args: [String]) -> String? {
        args.firstIndex(of: "--before").map { args[$0 + 1] }
    }

    private final class TaskBox: @unchecked Sendable {
        private let lock = NSLock()
        private var task: Task<SessionChatView.EarlierBatch, Never>?
        func set(_ task: Task<SessionChatView.EarlierBatch, Never>) { lock.withLock { self.task = task } }
        func cancel() { lock.withLock { task }?.cancel() }
    }

    func testCancelledBatchReadsNoFurtherPage() async {
        let box = TaskBox()
        let runner = GatedRunner { args in
            guard let before = Self.before(args) else { return self.page([self.agent("e90")], before: "e90") }
            return self.page([self.marker("m-\(before)")], before: "m-\(before)")
        }
        let store = SessionFeedStore(sessionID: 7, runner: runner)
        await store.refresh()
        // The pane goes while the second page is being read.
        runner.onCall = { n in if n == 3 { box.cancel() } }
        let batch = Task { await SessionChatView.pageEarlier(store: store, retry: false) }
        box.set(batch)
        let result = await batch.value
        XCTAssertEqual(result, .stopped)
        XCTAssertEqual(runner.calls.count, 3, "the page in flight finishes; no further page is read")
    }

    func testPollDuringAMarkerOnlyPageDoesNotEndTheBatch() async {
        let runner = GatedRunner(holds: { Self.before($0) == "e90" }, respond: { args in
            if args.contains("--after") {
                return .success(#"{"session_id":7,"cursor":"c2","entries":[\#(self.agent("e150"))],"subagents":[]}"#)
            }
            switch Self.before(args) {
            case "e90": return self.page([self.marker("m1")], before: "m1")
            case "m1": return self.page([self.agent("e70")], before: nil)
            default: return self.page([self.agent("e90")], before: "e90")
            }
        })
        let store = SessionFeedStore(sessionID: 7, runner: runner)
        await store.refresh()
        let batch = Task { await SessionChatView.pageEarlier(store: store, retry: false) }
        for await _ in runner.reached { break }
        // A poll while the marker-only page is held: its read queues behind it.
        let polling = Task { await store.refresh() }
        await Task.yield()
        runner.open()
        let result = await batch.value
        await polling.value
        XCTAssertEqual(result, .added)
        XCTAssertEqual(runner.calls.compactMap(Self.before), ["e90", "m1"],
                       "the poll's new tail entry never counts as the marker page's own")
        XCTAssertEqual(WorkchatFeedAdapter.dialog(store.entries).map(\.id), ["e70", "e90", "e150"])
    }

    func testStalledBatchShowsTheLoadEarlierButton() {
        XCTAssertTrue(SessionChatView.loadsEarlierAtTop(pagingStalled: false))
        XCTAssertFalse(SessionChatView.loadsEarlierAtTop(pagingStalled: true),
                       "after the cap the feed draws ChatUI's button instead of the self-loading row")
        XCTAssertEqual(SystemRow.earlierLabel, "Load earlier messages")
    }
}

/// A thread-safe list a `@Sendable` stub appends to.
/// One lookup held until the test resumes it; `untilStarted` returns once it is held. No clock, no blocked thread.
private final class HeldLookup: @unchecked Sendable {
    private let lock = NSLock()
    private var held: CheckedContinuation<String?, Never>?
    private let started = StateSignal()

    func hold() async -> String? {
        await withCheckedContinuation { continuation in
            lock.withLock { held = continuation }
            started.changed()
        }
    }

    func untilStarted() async {
        await started.until { [self] in lock.withLock { held != nil } }
    }

    func resume(with file: String?) {
        let continuation = lock.withLock { () -> CheckedContinuation<String?, Never>? in
            defer { held = nil }
            return held
        }
        continuation?.resume(returning: file)
    }
}

private final class LockedLog: @unchecked Sendable {
    private let lock = NSLock()
    private var items: [String] = []
    var values: [String] { lock.withLock { items } }
    func append(_ item: String) { lock.withLock { items.append(item) } }
    func contains(_ item: String) -> Bool { lock.withLock { items.contains(item) } }
    func remove(_ item: String) { lock.withLock { items.removeAll { $0 == item } } }
}
