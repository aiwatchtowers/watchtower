import ChatUI
import Foundation
import GRDB
import Observation
import WatchtowerCore
import WatchtowerInterface

/// The app's one Inbox setup and which screen the Inbox tab shows (spec
/// 2026-12-30-inbox-setup-mac, "For the builder"). The model lives here, so
/// leaving the tab ends neither the owner's words nor the AI's work.
@MainActor
@Observable
final class InboxSetupCenter {
    /// Nil without a database, and in a test run that attaches none.
    private(set) var model: InboxSetupViewModel?
    /// The model's own tower, for Learned Rules: of the same workspace.
    private(set) var rulesTower: (any InboxSetupTower)?
    /// The Inbox was opened by itself, not on something. The setup shows only
    /// then, so any way in that does not say so shows the usual Inbox.
    fileprivate(set) var openedByItself = false
    /// Counts the requests to open the setup in Tune.
    fileprivate(set) var tuneRequests = 0
    /// The request the Inbox tab has followed.
    @ObservationIgnored private var tuneRequestTaken = 0
    /// The models before this one, still writing their last words.
    @ObservationIgnored private var leaving: Task<Void, Never>?

    /// Every assignment of the tab ends the mark, also one of the same tab:
    /// a second press on a notification sends the open Inbox to its message.
    /// A refused save the owner was told of ends with it; one that came while
    /// they were elsewhere waits for the Inbox to open by itself.
    func destinationSet() {
        guard openedByItself else { return }
        openedByItself = false
        model?.forgetRefusal()
    }

    /// Right after a save the model knows better than the feed does. After a
    /// refused one the setup is not new any more, here or in the feed, and
    /// stays all the same: the usual Inbox would look like a save.
    func showsSetup(_ feed: Feed?) -> Bool {
        guard openedByItself else { return false }
        return model?.wasRefused == true || (feed?.setup?.isNew == true && model?.isDone != true)
    }

    /// True once for each request, also one from before the tab was there.
    func takeTuneRequest() -> Bool {
        guard tuneRequestTaken != tuneRequests else { return false }
        tuneRequestTaken = tuneRequests
        return true
    }

    /// Another database's model. The one before ends at once, but for the
    /// words it has not written: they go out on its own, to its own
    /// workspace's tower, and nothing here waits for them.
    func attach(_ next: InboxSetupViewModel?, rulesTower: (any InboxSetupTower)? = nil) {
        guard next !== model else { return }
        let old = model
        model = next
        tuneRequestTaken = tuneRequests // its words were for the model before
        self.rulesTower = rulesTower
        guard let old else { return }
        old.stop()
        leaving = Task { [leaving] in
            await old.finishForQuit()
            await leaving?.value
        }
    }

    /// Ends the call and the timers; writes nothing.
    func stop() {
        model?.stop()
    }

    /// The words not written yet, this model's and the ones' before it: 2
    /// seconds at most, since the earlier ones began earlier.
    func finishForQuit() async {
        let leaving = leaving
        await model?.finishForQuit()
        await leaving?.value
    }
}

extension InboxSetupViewModel {
    /// The owner has set the Inbox up or skipped it, as last read or saved.
    /// It is never new again.
    var isDone: Bool { !state.isEmpty && state != "new" }

    /// A model that reads and writes through a tower client of its own, bound
    /// to one workspace: the app's client looks up the active workspace for
    /// every connection, and the last words of a workspace that was left must
    /// not land in the next one's row. It never restarts the daemon, which is
    /// the app's client's to do.
    static func over(
        _ transport: any TowerTransport,
        reader: any DatabaseReader,
        draft: any InboxSetupDrafting = InboxSetupDraftCLI(),
        clock: any Clock<Duration> = ContinuousClock()
    ) -> InboxSetupViewModel {
        over(client(transport, clock: clock), reader: reader, draft: draft, clock: clock)
    }

    static func client(_ transport: any TowerTransport, clock: any Clock<Duration> = ContinuousClock()) -> TowerClient {
        TowerClient(transport: transport, clock: clock, restartDaemon: nil, startDaemon: nil)
    }

    static func over(
        _ client: TowerClient,
        reader: any DatabaseReader,
        draft: any InboxSetupDrafting = InboxSetupDraftCLI(),
        clock: any Clock<Duration> = ContinuousClock()
    ) -> InboxSetupViewModel {
        InboxSetupViewModel(
            tower: InboxSetupTowerLive(client: client), draft: draft,
            store: InboxSetupWordsTable(reader: reader, tower: client), clock: clock)
    }
}

extension AppState {
    /// The setup of the database just wired. None in a test run, which never
    /// reaches a daemon: a test attaches its own.
    func startInboxSetup(dbPool: DatabasePool) {
        guard screenTower != nil else { return inboxSetup.attach(nil) }
        let workspace = (dbPool.path as NSString).deletingLastPathComponent
        let client = InboxSetupViewModel.client(SocketTransport(workspace: workspace))
        inboxSetup.attach(.over(client, reader: dbPool), rulesTower: InboxSetupTowerLive(client: client))
    }

    /// The Inbox by itself: the setup while there is none yet. The mark comes
    /// after the tab, whose assignment clears it. Pressed again it leaves the
    /// screen as it is. The setup may take the place of a field, so what is
    /// still being composed or dictated there is written first.
    func openInboxByItself() {
        guard selectedDestination != .inbox || !inboxSetup.openedByItself else { return }
        ComposedText.commit()
        selectedDestination = .inbox
        inboxSetup.openedByItself = true
    }

    /// The menu's selection: a press on Inbox there opens it by itself.
    var pickedDestination: SidebarDestination {
        get { selectedDestination }
        set {
            if newValue == .inbox { openInboxByItself() } else { selectedDestination = newValue }
        }
    }

    /// Words from a chat: into the field, and the setup opens on them, in Tune
    /// once there is one. Nothing is saved and no AI is called. The returned
    /// task reads a setup the model has not read yet, since until then it
    /// keeps no words; for a test to await.
    @discardableResult
    func receiveInboxSetup(words: String) -> Task<Void, Never>? {
        guard let model = inboxSetup.model else { return nil }
        // A phrase still in the setup's field or the chat's goes before them.
        ComposedText.commit()
        model.receive(words: words)
        let listed = actionStripViewModel?.towerFeed?.setup?.state
        openInboxSetup(state: model.isDone ? model.state : listed ?? model.state)
        guard model.state.isEmpty else { return nil }
        return Task {
            await model.load()
            // Not when the owner has gone elsewhere, or Tune is open already.
            guard inboxSetup.model === model, inboxSetup.openedByItself, model.isDone else { return }
            openInboxSetup(state: model.state)
        }
    }

    /// `state` "": not known yet, so the Inbox by itself until it is.
    private func openInboxSetup(state: String) {
        guard !["", "new"].contains(state) else { return openInboxByItself() }
        selectedDestination = .inbox
        inboxSetup.tuneRequests += 1
    }

    /// The quit's words: one still being composed or dictated reaches the
    /// model first. Before the daemon stops, since it writes them.
    func finishInboxSetupForQuit() async {
        ComposedText.commit()
        await inboxSetup.finishForQuit()
    }

    /// The quit's first step: every chat and the setup, in this order.
    func endChatsForQuit() async {
        // First: no new turn and no daemon start from here on.
        await beginStopForGood()
        await finishInboxSetupForQuit()
        await observedProviderConnection?.cancelAndWait()
        // An embedded chat's reply keeps all it streamed: its writes
        // await the writer (board #670), so the quit waits for them.
        await embeddedChatCenter.finishAllAsPartialForQuit()
        // The engine ends every chat turn (partial kept) and reaps the
        // sessions (`chat_shutdown`), else `watchtower chat shutdown`.
        await shutdownChat()
    }
}
