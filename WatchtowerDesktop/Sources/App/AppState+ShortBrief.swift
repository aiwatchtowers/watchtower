import AppKit
import Foundation
import GRDB
import OSLog
import WatchtowerCore
import WatchtowerInterface

private let shortBriefLog = Logger(subsystem: Constants.bundleID, category: "inbox")

/// The short brief's buttons (quiet start Task 18): Reply, Prepare and Open
/// of a line, each through the way in its record already has.
extension AppState {
    nonisolated static let briefMessageNotFound = "This message is no longer in the Inbox."
    nonisolated static let briefMessageNotOpened = "This message could not be opened."

    /// Opens the record of `line`: a message's card (its reply field with
    /// Reply), a target in Targets, a thread's card, a ticket's page in the
    /// browser, a workbench's board, a meeting's page with its preparation.
    /// A kind this build does not know opens nothing (its line has no
    /// button). The returned task is the Inbox's own opening, for a test to await.
    @discardableResult
    func openBriefLine(
        _ line: BriefLine, openURL: @escaping (URL) -> Void = { NSWorkspace.shared.open($0) }
    ) -> Task<Void, Never>? {
        switch line.refKind {
        case .inboxItem:
            guard let id = Int(line.refID) else { return nil }
            selectedDestination = .inbox
            return Task { await openBriefMessage(id, reply: line.action == .reply, openURL: openURL) }
        case .target:
            if let id = Int(line.refID) { navigateToTarget(id) }
        case .track:
            if let id = Int(line.refID) { return navigateToTrack(id) }
        case .issue:
            openWebPage(line.link, openURL)
        case .event:
            navigateToCalendarEvent(line.refID)
        case .workbench:
            if let id = Int64(line.refID) { navigateToWorkbench(WorkbenchRoute(projectID: id, pane: .board)) }
        case .unknown:
            break
        }
        return nil
    }

    /// The message in the Inbox; one no list shows (Waiting for me is off,
    /// its folder is hidden) opens where it was written instead. Only a
    /// message whose row is gone is called gone.
    private func openBriefMessage(_ id: Int, reply: Bool, openURL: (URL) -> Void) async {
        guard let strip = actionStripViewModel, await !strip.openBriefMessage(id, reply: reply) else { return }
        guard let pool = databaseManager?.dbPool else {
            strip.lastError = Self.briefMessageNotOpened
            return
        }
        do {
            let page = try await pool.read { db in
                try InboxQueries.fetchByID(db, id: id).map { try Self.page(of: $0, db) }
            }
            guard let page else {
                strip.lastError = Self.briefMessageNotFound
                return
            }
            if !openWebPage(page, openURL) { strip.lastError = Self.briefMessageNotOpened }
        } catch {
            shortBriefLog.error("reading message \(id) of the brief: \(error.localizedDescription, privacy: .public)")
            strip.lastError = Self.briefMessageNotOpened
        }
    }

    /// The link of `item`; a tracker's message stores none, so its ticket's
    /// page (its key is the item's channel, its account is not known). "" when
    /// there is neither, or live tickets of several accounts share the key.
    nonisolated private static func page(of item: InboxItem, _ db: Database) throws -> String {
        guard item.permalink.isEmpty else { return item.permalink }
        let tracker: TrackerIssue.Tracker
        if item.triggerType.hasPrefix("jira_") {
            tracker = .jira
        } else if item.triggerType.hasPrefix("linear_") {
            tracker = .linear
        } else {
            return ""
        }
        return try TrackerQueries.fetchOnlyLiveIssue(db, tracker: tracker, key: item.channelID)?.browseURL?.absoluteString ?? ""
    }

    /// Opens `link` when it is a web page; a link is text from outside.
    @discardableResult
    private func openWebPage(_ link: String, _ openURL: (URL) -> Void) -> Bool {
        guard let url = URL(string: link), case let .web(page)? = InboxCardLinkPolicy.route(url, navScreens: []) else {
            return false
        }
        openURL(page)
        return true
    }
}
