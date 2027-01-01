# Connections tab

One tab of the main window for every account Watchtower reads from, and for the assistant's Quick Connections. It shows an overview with a card per service, and a detail view per service.

## Getting there

- `SidebarDestination.connections` is the first item of TOOLS. It has no feature or source gate, and `EmptyStateCopyTable.exempt` lists it because the overview always has a card per service.
- `AppState.selectedConnection` holds the open service; nil is the overview. The service list never deselects: only **All Connections** goes back.
- `AppState.openConnections(_:page:)` selects the tab, the service and the page. Callers outside the main window also call `bringMainWindowForward()`. A sidebar click and a `watchtower-nav://connections` link open the overview.
- Every way in lands here: the sidebar's "+ Connect…", **Connect** in an empty state or on Home (`ConnectionService(readinessSource:)`; a source that names several services opens the overview), the links to Jira boards, **Open Connections** in Inbox, Your day and Settings, and a purge notice or banner (`openAccountConnection(source:)`).
- Raw values of removed tabs (`search`, `boards`) in `sidebar.hiddenItems` decode to nil and hide nothing; a link to them is plain text (`ConnectionsTabTests.testRemovedTabsInStoredValuesAreIgnored`).
- The chat prompt's list of screens (`appGuideNavRule`) names `connections`.

## Overview and detail

- `ConnectionsTabView` shows `ConnectionsOverview` or `ConnectionsDetailSplit`. `ConnectionsOverviewContent` is a pure view of `[ConnectionSummary]`. The split is the service list beside the detail views from `Views/Settings/`, with the shared `ConfigSaveBar`.
- The overview has a banner per service that needs the owner (**Reconnect** opens it), the **Companies** zone, a card per source and the Quick Connections card. **Connect…** lists the services the policy allows, then **Set up for my company** and **Connect with a company code** (`CompanyConnectionsPresentation.connectMenuCompanyActions`).
- The daemon and the CLI write accounts from other processes, so the tab reads every account view model again when it appears (`refreshConnectionAccounts`). For the sidebar badge, a click on any other tab reads them at most once a minute (`refreshConnectionAccountsIfStale`).
- After a source is connected, `FeatureSuggestionSheet` offers the features it makes useful. It belongs to the main window (`FeatureSuggestionPresenter`), not to Settings.

## Status: one rule

- `ConnectionSummary` computes a service's status with `ConnectionStatusLogic.enabledFilteredStatus` over its accounts. `problems` are the enabled accounts that are not OK, each with its error or its status.
- A service whose accounts could not be read is `unknown`: "Couldn't read accounts", a grey dot, no invitation to connect and no badge. Never show it as "not connected".
- `needsAttention` means status `.error` and a source that the organisation's policy does not block: the owner cannot repair a blocked one. The banners and the red sidebar badge (`AppState.connectionsAttentionCount`) both use it. The badge counts services, not accounts.
- `ConnectionSummary.notice` is a quiet line under the status, such as "Shared app retiring" for Slack. It never raises the badge.

## Pages inside a service

`ConnectionPage.pages(for:hasJiraSite:)` decides which pages a service has. With more than one, `ConnectionsDetailSplit` shows a picker above the detail.

| Service | Pages |
|---|---|
| Jira with a site | **Accounts** (sites by company, Confluence spaces), **Boards** (`JiraBoardsSettingsView`), **People** (`JiraUserMappingSettingsView`), **Sync** (`JiraSyncInfoView`, `JiraFeaturesSettingsView`) |
| Jira without a site | **Accounts**, no picker |
| Slack | **Workspaces** (mode, company setup records, connect section, accounts), **Reaction commands** (a pointer to Automations) |
| Others | none |

- `AppState.connectionPages` keeps the choice per service in memory only; a relaunch opens the first page. `ConnectionPage.resolved` falls back to the first page when the stored one is not there, so a request for Boards before a site is connected shows Accounts.
- A page passed to `openConnections` is selected and closes an open Jira drill-in; no page keeps the stored one. Reconnect, purge and connect routes pass the service's accounts page (`ConnectionPage.accountsPage(for:)`).
- The Jira drill-in (`AppState.jiraDrillIn`) opens a board's profile inside Boards or the features detail inside Sync, and shows only on its own page. It closes when the owner opens another service. `validateJiraDrillIn` closes one whose site or board is gone; a failed read keeps it.
- Every Jira page stays alive under the one on screen (`JiraPageSlot`: hidden, no clicks, no focus, no accessibility). That is on purpose: a running Sync, Fetch Boards or Resolve keeps its state and its error when the page changes.
- Sheets and dialogs hang on the whole detail, not on a page. A connect request in Slack switches to Workspaces first, then opens the section.

## State that must survive navigation

These live on `AppState`, so closing a sheet, changing the service or leaving the tab does not lose them:

- `slackAuthFlow`: a Slack connect, reconnect or disconnect in flight;
- `slackConnectListener` (the `slack connect serve` child), `slackConnectFlow` and `slackAppSetup`: the connect flow and the company setup ([slack-full.md](slack-full.md));
- `companySetup` and `companiesZone`: the company wizard and the zone's state;
- `sharedConfig`: the one in-memory `ConfigService` that the tab and the Settings window both edit, so neither saves an old copy over the other's change. Both read config.yaml again when they appear, unless an edit waits for Save (`reloadUnlessEdited`). `hasUnsavedEdits` compares the settings fields by reflection with the last read or save.

## Slack

Top to bottom in the detail: the shared-app banner (`SlackSharedAppBannerSlot`, drawn by the split above the picker), **Slack mode**, the company setup's record rows, **Connect your workspace's app** (folded behind **Connect another workspace…** in Full), **Slack Workspaces**. **Add Slack Account** is there only when the build has a baked Slack app (`builtin_app`). The texts and states are in [slack-live.md](slack-live.md) (mode) and [slack-full.md](slack-full.md) (setup, connect, banner).

## Companies

- `CompaniesZone` shows `CompaniesZoneModel`: loading, a read failure with **Try again** (never "no company"), an invitation, or a card per stored company with what is and is not connected. A draft shows **Continue setup**. The code field opens by itself while the port of the connect listener is busy.
- The Google, Jira, Linear, Email and Slack details group accounts by company (`CompanyAccountGroups`), then own project, API tokens or keys, the shared app and **Other accounts**.
- **Add Account → Connect Gmail** in Email opens the Google detail on a public build (`CompanyConnectionsPresentation.gmailRoute`): on the own Google project page, unless a stored company has a Google app, the policy blocks it, or a company file could not be read. The **Add Google Account** sheet shows Gmail switched off with the reason (`sharedGoogleGmailNote`). A company's own build keeps the switch, because its baked client is that company's app.

Everything else about companies is in [company-setup.md](company-setup.md).

## Tests

`ConnectionsTabTests`, `JiraConnectionDetailTests`, `CompanyEntryPointsTests`, `HomeLinkTests`, `SidebarSectionTests`, `EmptyStateCopyCoverageTests`, `NotificationRouteTests`. Shots in `DesignShotCatalog`: `connections-overview`, `connections-blocked`, `connections-jira-pages`, `connections-slack-pages`.
