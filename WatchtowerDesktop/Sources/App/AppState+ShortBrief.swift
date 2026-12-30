import AppKit
import Foundation
import OSLog
import WatchtowerCore
import WatchtowerInterface

private let shortBriefLog = Logger(subsystem: Constants.bundleID, category: "inbox")

/// The short brief's buttons (quiet start Task 18): Reply, Prepare and Open
/// of a line, each through the way in its record already has.
extension AppState {
    nonisolated static let briefMessageNotFound = "This message is no longer in the Inbox."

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
    /// its folder is hidden) opens where it was written instead.
    private func openBriefMessage(_ id: Int, reply: Bool, openURL: (URL) -> Void) async {
        guard let strip = actionStripViewModel, await !strip.openBriefMessage(id, reply: reply) else { return }
        var permalink = ""
        do {
            permalink = try await databaseManager?.dbPool.read { try InboxQueries.fetchByID($0, id: id)?.permalink } ?? ""
        } catch {
            shortBriefLog.error("reading message \(id) of the brief: \(error.localizedDescription, privacy: .public)")
        }
        if !openWebPage(permalink, openURL) { strip.lastError = Self.briefMessageNotFound }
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
