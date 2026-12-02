import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Pages per connection (connections screens spec §1): the service list
/// beside Jira's detail with its four-page picker on Accounts (two sites),
/// and Slack's two-page picker on Reaction commands. Sample data only.
@MainActor
enum ConnectionPagesShotFixtures {
    static func jira() async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) } // the open pool keeps reading the unlinked file
        try await pool.write { db in
            try TestDatabase.insertJiraAccount(db, siteURL: "https://acme.atlassian.net", siteName: "acme")
            try TestDatabase.insertJiraAccount(db, siteURL: "https://example.atlassian.net", siteName: "example")
        }
        let (appState, _) = LinearConnectionDetailTests.wired()
        let vm = JiraAccountsViewModel(dbPool: pool, daemon: FakeDaemonRestarter()) { nil }
        appState.jiraAccountsViewModel = vm
        await vm.refreshAsync()
        appState.openConnections(.jira, page: .accounts)
        return AnyView(ConnectionsDetailSplit(service: .jira).environment(appState))
    }

    static func slack() -> AnyView {
        let (appState, _) = LinearConnectionDetailTests.wired()
        appState.openConnections(.slack, page: .reactionCommands)
        return AnyView(ConnectionsDetailSplit(service: .slack).environment(appState))
    }
}
