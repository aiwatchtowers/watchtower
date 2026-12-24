import AppKit
import ChatUI
import ChatWire
import DesignKit
import SwiftUI
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// The main chat's live line, the list of its helpers and one helper's feed (spec 2026-12-19-chat-finish §6). The real
/// views over a chat whose client answers with synthetic pages.
@MainActor
enum ChatHelperShotFixtures {
    private static var chats: [ChatViewModel] = []
    private static var poolPaths: [String] = []
    private static let start = Date(timeIntervalSince1970: 1_794_000_000)
    private static let now = start + 72

    static func cleanUp() {
        chats.forEach { $0.conversation.stop() }
        chats = []
        poolPaths.forEach(TestDatabase.cleanup(path:))
        poolPaths = []
    }

    static let shots: [DesignShot] = [
        DesignShot(name: "chat-live-line", size: NSSize(width: 760, height: 460)) { chat(running: true) },
        DesignShot(name: "chat-live-line-steps", size: NSSize(width: 760, height: 460)) { chat(running: true, steps: true) },
        DesignShot(name: "chat-live-line-finished", size: NSSize(width: 760, height: 460)) { chat(running: false) },
        DesignShot(name: "chat-helpers-working", size: NSSize(width: 420, height: 0)) { list(running: true) },
        DesignShot(name: "chat-helpers-finished", size: NSSize(width: 420, height: 0)) { list(running: false) },
        DesignShot(name: "chat-helper-running", size: NSSize(width: 760, height: 520)) { helper(running) },
        DesignShot(name: "chat-helper-waiting", size: NSSize(width: 760, height: 520)) { helper(waiting) },
        DesignShot(name: "chat-helper-failed", size: NSSize(width: 760, height: 520)) { helper(failed, status: "failed") },
        DesignShot(name: "chat-helper-read-error", size: NSSize(width: 760, height: 520)) { helper(nil) }
    ]

    // MARK: - Samples

    private static func row(
        _ id: Int64, _ name: String, _ status: String, at: TimeInterval, took: TimeInterval = 0, action: String = "", error: String = ""
    ) -> ChatFeed.Helper {
        .init(id: id, toolID: "a\(id)", step: id == 31 ? 1 : nil, type: "Explore", description: name, status: status,
              startedAt: start + at, endedAt: status == "running" ? nil : start + at + took, action: action, steps: 4, rev: "1",
              error: error)
    }

    private static let working = [
        row(31, "last year's numbers, North and South", "running", at: 24, action: "Reading North region 2025"),
        row(32, "open questions in the report threads", "running", at: 41, action: "Searching the report channel")
    ]
    private static let ended = [
        row(33, "budget by quarter", "done", at: 4, took: 20),
        row(34, "regional headcount", "failed", at: 6, took: 80, error: "the chat stopped before it finished"),
        row(35, "the old template", "stopped", at: 8, took: 12)
    ]

    private static func event(_ seq: Int64, text: String) -> ChatHelperPage.Event {
        .init(seq: seq, kind: "text", text: text, startedAt: start)
    }

    private static func event(_ seq: Int64, _ summary: String, done: Bool = true, waiting: Bool = false) -> ChatHelperPage.Event {
        .init(seq: seq, kind: "tool", name: "Read", ok: done ? true : nil, isWaiting: waiting, summary: summary,
              startedAt: start + 60, endedAt: done ? start + 62 : nil)
    }

    private static let task = "Find last year's numbers for the North and South regions and compare them by quarter."
    private static let opening = [
        event(0, text: "I start with the two regional reports."), event(1, "Reading North region 2025"),
        event(2, "Reading South region 2025"), event(3, text: "North is complete. South has no figures for the fourth quarter.")
    ]
    private static let running = ChatHelperPage(task: task, status: "running", dropped: 120, events: opening + [
        event(4, "Searching the report channel", done: false)
    ], nextSeq: 4)
    private static let waiting = ChatHelperPage(task: task, status: "running", events: opening + [
        event(4, "Send a message to #reports", done: false, waiting: true)
    ], nextSeq: 4)
    private static let failed = ChatHelperPage(task: task, status: "failed", error: "the chat stopped before it finished",
                                               events: opening, nextSeq: 3)

    // MARK: - Views

    private final class Client: ChatClient, @unchecked Sendable {
        let page: ChatHelperPage?
        init(_ page: ChatHelperPage?) { self.page = page }
        func send(_ op: ChatOperation) async throws -> ChatEcho {
            guard case .chatHelper = op else { return .applied(.none) }
            return page.map { .applied(.helper($0)) } ?? .refused(code: "failed", message: "")
        }
        func feed(_ conversation: Int64) -> AsyncStream<ChatFeedUpdate> { AsyncStream { _ in } }
        func list() -> AsyncStream<ChatListUpdate> { AsyncStream { _ in } }
        var reachability: AsyncStream<ChatReachability> { AsyncStream { _ in } }
    }

    private static func model(_ helpers: [ChatFeed.Helper], running: Bool, page: ChatHelperPage? = nil) throws -> ChatViewModel {
        let (pool, path) = try TestDatabase.createPool()
        poolPaths.append(path)
        let vm = ChatViewModel(client: Client(page), dbPool: pool, provider: .claude)
        chats.append(vm)
        vm.select(conversationID: 7)
        vm.conversation.stop()
        let reply = ChatFeed.Message(
            id: 2, role: "assistant", text: "I compare the budget with last year's numbers.", status: running ? "partial" : "complete",
            createdAt: start,
            steps: [
                .init(name: "Read", outcome: .succeeded, summary: "Reading the report template", startedAt: start, endedAt: start + 2),
                .init(name: "Agent", outcome: running ? .running : .succeeded, summary: "Explore — last year's numbers", startedAt: start + 24),
                .init(name: "Read", outcome: running ? .running : .succeeded, summary: "Reading Budget 2026", startedAt: start + 30)
            ], helpers: helpers)
        vm.conversation.store.apply(.snapshot(ChatFeed(
            conversation: .init(id: 7, title: "Q4 report", lease: running ? .init(owner: "hub", turnID: "t1") : nil),
            messages: [.init(id: 1, role: "user", text: "Write the Q4 report", createdAt: start), reply]
        )))
        return vm
    }

    private static func framed(_ view: some View) -> AnyView {
        AnyView(view
            .environment(AppState())
            .macChatStyle(hooks: ChatMacArtifactHooks())
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
            .detailBackground())
    }

    private static func chat(running: Bool, steps: Bool = false) -> AnyView {
        do {
            let vm = try model(running ? working + ended : ended, running: running)
            if steps { vm.livePanes.toggleSteps(vm.livePaneKey) }
            return framed(ChatHelperCover(chatVM: vm) {
                ChatThreadView(chatVM: vm, ownerName: "Alex")
                ChatLiveLine(chatVM: vm, referenceDate: now)
                MainChatComposer(chatVM: vm, maxHeight: 120)
            })
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    private static func list(running: Bool) -> AnyView {
        let helpers = running ? working + ended : ended
        let message = ChatFeed.Message(id: 2, role: "assistant", text: "", status: running ? "partial" : "complete", createdAt: start,
                                       helpers: helpers)
        let list = WorkchatLivePresentation.agentsList(
            snapshot: ChatLiveWork.snapshot(messages: [message], running: running, now: now), error: nil, feedLoaded: true,
            feedError: nil, done: ended.map(ChatLiveWork.reference), idle: !running, now: now)
        return AnyView(LiveAgentsList(list: list, finished: ChatLiveWork.finished(ended), paneKey: "shot",
                                      memory: WorkchatPaneMemory()) { _ in }
            .detailBackground())
    }

    private static func helper(_ page: ChatHelperPage?, status: String = "running") -> AnyView {
        do {
            let row = status == "running" ? working[0] : row(31, "last year's numbers, North and South", status, at: 0, took: 80,
                                                             error: "the chat stopped before it finished")
            let vm = try model([row], running: status == "running", page: page)
            vm.openHelper(31)
            // The read runs on a task: let it land before the shot draws.
            RunLoop.main.run(until: Date().addingTimeInterval(0.2))
            guard let opened = vm.openedHelper else { return AnyView(Text("no helper")) }
            return framed(ChatHelperFeedView(chatVM: vm, opened: opened, referenceDate: now))
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }
}
