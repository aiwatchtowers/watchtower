import Foundation
import GRDB

/// A Google sign-in ends here, not in the Meetings tab: the owner may have left
/// it. Home and the sidebar follow the new account all the same, and an event
/// link that waited for a calendar goes when none came.
extension AppState {
    func initGoogleAccounts(dbPool: DatabasePool) {
        let vm = GoogleAccountsViewModel(dbPool: dbPool, readsAccountFlags: !Self.runsUnderXCTest)
        vm.onAccountsChanged = { [weak self] in await self?.accountsChanged() }
        vm.refresh()
        googleAccountsViewModel = vm
        // The sidebar reads its `calendar`, so it needs the pool from the start.
        adopt(.shared, dbPool: dbPool)
    }

    /// Gives `flow` its database, and hears of its end. The app's one flow
    /// (`GoogleConnectFlow.shared`) is made before any database is open.
    func adopt(_ flow: GoogleConnectFlow, dbPool: DatabasePool) {
        flow.configure(dbPool: dbPool)
        flow.onSignInEnded = { [weak self, weak flow] in
            guard let self, let flow else { return }
            await signInEnded(flow)
        }
        // Why the flow's own sign-in failed says nothing of the next one.
        googleAccountsViewModel?.onSignInStarted = { [weak flow] in flow?.error = nil }
        // The accounts read themselves again and run `accountsChanged`.
        googleAccountsViewModel?.onSignInEnded = { [weak self, weak flow] in
            guard let self, let flow else { return }
            let link = pendingCalendarEventID
            Task { await self.rereadAndDropLink(link, google: flow) }
        }
    }

    /// What a sign-in through the accounts does at its end (`accountsChanged`),
    /// and then a link that waited for a calendar goes if none came.
    private func signInEnded(_ flow: GoogleConnectFlow) async {
        let link = pendingCalendarEventID
        // The accounts' own reload runs `accountsChanged`, unless it failed.
        if await googleAccountsViewModel?.refreshAsync(quiet: true) == nil { await accountsChanged() }
        await rereadAndDropLink(link, google: flow)
    }

    private func rereadAndDropLink(_ link: String?, google flow: GoogleConnectFlow) async {
        await flow.calendar.checkStatusAsync()
        await calendarAccountsViewModel?.refreshAsync()
        dropLink(link, google: flow)
    }

    /// Without a calendar `link` leads nowhere, and goes without a word, unless
    /// a newer one took its place.
    func dropLink(_ link: String?, google flow: GoogleConnectFlow) {
        guard let link, pendingCalendarEventID == link,
              readPresence(google: flow).linkAction(signInRunning: isGoogleSignInRunning(flow)) == .drop
        else { return }
        NSLog("Meetings: deep-linked event %@ dropped: no calendar", link)
        pendingCalendarEventID = nil
    }

    /// A Google sign-in runs, wherever it was started.
    func isGoogleSignInRunning(_ flow: GoogleConnectFlow) -> Bool {
        flow.isRunning || googleAccountsViewModel?.isConnecting == true
    }

    /// What the last reads say of the calendars. Any source counts: a Google
    /// account, or one CalDAV or ICS account that works.
    func readPresence(google flow: GoogleConnectFlow) -> CalendarPresence {
        let status = flow.calendar
        let accounts = calendarAccountsViewModel
        return .next(
            after: calendarPresence,
            google: status.hasRead ? status.isConnected : nil,
            other: accounts?.hasRead == true ? accounts?.accounts.contains { $0.isOK } : nil,
            readFailed: status.readFailed || accounts?.readError != nil,
            signInRunning: isGoogleSignInRunning(flow))
    }
}
