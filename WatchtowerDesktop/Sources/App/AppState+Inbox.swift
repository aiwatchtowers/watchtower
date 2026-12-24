import AppKit
import GRDB
import OSLog
import WatchtowerCore

private let inboxLog = Logger(subsystem: Constants.bundleID, category: "inbox")

/// What an Inbox card's buttons do (spec B2): a press emits an
/// `InboxCardCommand` and this carries it out. A failure the owner must see
/// lands in the Inbox's error banner (`actionStripViewModel.lastError`).
extension AppState {
    nonisolated static let inboxNoWorkbench =
        "There is no workbench to hand this card to. Create one in Workbench first."

    /// The workbenches a card can be handed to: the Workbench tab's list.
    var inboxWorkbenches: [Workbench] {
        workbenchesViewModel?.summaries.map(\.project) ?? []
    }

    /// The screens an Inbox card's `watchtower-nav://` link may open: the
    /// chat's set (`visibleHelpScreenIDs`) plus Settings, whose known links
    /// `InboxCardLinkPolicy` lists. Chat answers and Markdown keep the
    /// narrower set, so a Settings link there stays plain text.
    var inboxCardScreenIDs: Set<String> {
        visibleHelpScreenIDs.union([InboxCardLinkPolicy.settingsHost])
    }

    /// Opens Settings on `tab`, scrolled to `anchor` once the tab shows it
    /// (a tab without the section stays at its top). Writes nothing.
    func openSettings(_ tab: SettingsTab, anchor: SettingsAnchor?) {
        settingsTab = tab
        settingsAnchor = anchor
        openSettingsWindow?()
    }

    func perform(_ command: InboxCardCommand) async {
        switch command {
        case .openLink(let url):
            // Checked again at press time: a screen link opens only through
            // `openNavLink`, a Settings link opens the Settings window, a web
            // link goes to the system browser.
            switch InboxCardLinkPolicy.route(url, navScreens: inboxCardScreenIDs) {
            case .screen(let screen): openNavLink(screen)
            case let .settings(tab, anchor): openSettings(tab, anchor: anchor)
            case .web(let web): NSWorkspace.shared.open(web)
            case nil: break
            }
        case let .chat(subject, message):
            await openChatAboutInboxCard(subject, message: message)
        case let .agent(subject, task, ref, byAutomation):
            // The card's buttons already showed the picker where one was
            // needed; what still names no workbench is refused.
            switch InboxAgentHandoff.workbench(for: ref, cardWorkbenchID: subject.workbenchID,
                                               workbenches: inboxWorkbenches) {
            case .workbench(let id):
                await handInboxCardToAgent(subject, task: task, workbenchID: id, byAutomation: byAutomation)
            case .pick: actionStripViewModel?.lastError = Self.inboxNoWorkbench
            }
        case let .reply(outputID, action, contentHash):
            await actionStripViewModel?.pressReply(outputID: outputID, action: action, contentHash: contentHash)
        case .openAutomation(let card):
            openAutomationRun(automationID: card.automationID, runID: nil)
        case .proposeTarget(let press):
            await actionStripViewModel?.proposeTarget(press)
        case .openProposal(let id):
            await actionStripViewModel?.openProposal(id)
        case .tryAgainTarget(let id):
            await actionStripViewModel?.tryAgainTarget(id)
        case .openTarget(let id):
            navigateToTarget(id)
        }
    }

    /// Discuss in Chat and a Chat action: a new AI Chat with the card of any
    /// kind attached (`inboxChatAttachment`; the chat reads it as data) and
    /// `message` in the composer, which takes the keyboard. Nothing is sent;
    /// text the owner had typed is kept.
    func openChatAboutInboxCard(_ subject: InboxCardSubject, message: String) async {
        ensureChatViewModels()
        guard let chat = chatViewModel else { return }
        // A failed create says why on the chat itself.
        if let id = await chat.newConversation() {
            chatPanelModel?.selectedConversationID = id
            let attachment = Self.inboxChatAttachment(subject, outputs: actionStripViewModel?.outputRows ?? [])
            if await !chat.attachPasted(Data(attachment.markdown.utf8), name: attachment.name) {
                chat.errorMessage = "Couldn't attach the Inbox card to this chat."
            }
            chat.composer.draft = HelpChatPrefill.merge(draft: chat.composer.draft, prefill: message)
        }
        selectedDestination = .chat
        chat.requestComposerFocus()
    }

    /// The chat attachment of a card: an automation card keeps B's file
    /// (`inbox-card-<id>.md`, `attachmentMarkdown(card)` with its `ϟ X · run #N`
    /// line); every other kind is the subject's (`inbox-card-<kind>-<id>.md`).
    nonisolated static func inboxChatAttachment(
        _ subject: InboxCardSubject, outputs: [AutomationOutputCard]
    ) -> (name: String, markdown: String) {
        if case .output(let id) = subject.selection, let card = outputs.first(where: { $0.id == id }) {
            return ("inbox-card-\(id).md", InboxCardTexts.attachmentMarkdown(card))
        }
        return (subject.attachmentName, InboxCardTexts.attachmentMarkdown(subject))
    }

    /// A target's title when the card's has none: an automation card keeps
    /// its id ("Inbox card #5").
    nonisolated static func inboxTargetFallbackTitle(_ subject: InboxCardSubject) -> String {
        if case .output(let id) = subject.selection { return "Inbox card #\(id)" }
        return "Inbox card"
    }

    /// Hand to Agent… and an Agent action: a target on `workbenchID`'s board
    /// with the task's first line as its title and the whole task as its
    /// intent, then Work on It (a session starts), on the Workbench tab.
    ///
    /// `byAutomation`: an automation run wrote the task, and it may quote any
    /// source. While one stays on this Mac the press starts nothing: the task
    /// opens on the board, where the owner reads it and presses Work on It.
    func handInboxCardToAgent(
        _ subject: InboxCardSubject, task: String, workbenchID: Int64, byAutomation: Bool = false
    ) async {
        guard let workbenches = workbenchesViewModel, let cli = workbenches.cli else {
            actionStripViewModel?.lastError = "The Workbench is not ready."
            return
        }
        let ownerStarts = byAutomation && !LocalOnlySettings.current().ticked.isEmpty
        let firstLine = InboxCardTexts.targetTitle(fromTask: task)
        let title = firstLine.isEmpty ? Self.inboxTargetFallbackTitle(subject) : firstLine
        let priority = WorkbenchBoardCard.editablePriorities.contains(subject.priority) ? subject.priority : "medium"
        let targetID: Int64
        do {
            targetID = try await cli.addTarget(workbenchID: workbenchID, title: title, intent: task,
                                               priority: priority, parentID: nil)
        } catch {
            inboxLog.error("""
                handing card \(subject.attachmentName, privacy: .public) to workbench \(workbenchID): \
                \(error.localizedDescription, privacy: .public)
                """)
            actionStripViewModel?.lastError = "Couldn't create the target: \(error.localizedDescription)"
            return
        }
        selectedDestination = .workbench
        guard !ownerStarts else {
            workbenches.showNewTarget(targetID, projectID: workbenchID)
            return
        }
        // A failed start is shown on the workbench's own page.
        await workbenches.workOn(targetID: targetID, targetText: title, projectID: workbenchID)
    }

    /// A track card's **Make a Task** (R9): a target from the track's prefill
    /// (`TargetPrefillBuilder.fromTrack`, what Create Target's sheet showed),
    /// for today, opened in Targets (`createTask(from:)`). Returns the reason
    /// it failed, else nil.
    func makeTask(fromTrack track: Track) async -> String? {
        guard let db = databaseManager else { return "Database not available" }
        let prefill: TargetPrefill
        do {
            prefill = try await TargetPrefillBuilder.fromTrack(track, db: db)
        } catch {
            return "Couldn't prepare the task: \(error.localizedDescription)"
        }
        let failure = await createTask(from: prefill)
        if let failure {
            inboxLog.error("making a task from track \(track.id): \(failure, privacy: .public)")
        }
        return failure
    }

    /// A `save_automation` proposal's **Open Draft**: the recipe it proposes
    /// in the editor panel, unsaved — over the saved automation it replaces,
    /// or as a new draft in its scope. Only the owner's press there saves:
    /// refused when the file changed since the proposal, and then the
    /// proposal is settled as done (ask #1985). Opening or discarding the
    /// draft leaves the proposal pending.
    func openSaveProposalDraft(_ model: SaveAutomationCardModel) {
        let savedID = model.isNew ? nil : savedAutomationID(path: model.path)
        switch SaveProposalDraftOpening(model: model, savedID: savedID, workbenches: inboxWorkbenches) {
        case .existing(let id):
            openAutomationEditor(.existing(id, startText: model.recipeText), proposal: model.proposalLink)
        case .newDraft(let scope):
            openAutomationDraft(text: model.recipeText, scope: scope, proposal: model.proposalLink)
        case .workbenchGone(let id):
            actionStripViewModel?.lastError = "The workbench of this automation (#\(id)) is gone."
        }
    }

    private func savedAutomationID(path: String) -> Int64? {
        guard !path.isEmpty, let pool = databaseManager?.dbPool else { return nil }
        do {
            return try pool.read { db in try AutomationQueries.automationID(db, path: path) }
        } catch {
            inboxLog.error("reading the automation at a proposal's path: \(error.localizedDescription, privacy: .public)")
            return nil
        }
    }
}
