import ChatUI
import ChatWire
import SwiftUI
import WatchtowerDesign
import WatchtowerInterface
import XCTest
@testable import WatchtowerMobile

/// Always-on host Phase 1 UI spec (board #2903), design only: the phone's screens of §4 and §5
/// (`docs/superpowers/specs/2026-12-13-aoh-phase1-ui-design.md`), drawn with the real phone views — the switcher chip
/// (`HubSwitcherChipView`), the hub list sheet (`HubListSheetContent`), Settings → Towers' rows (`HubListRow`,
/// `SwipeRow`), the Inbox's rows and card parts (`InboxCardRow`, `PhoneArtifactView`, `PrimaryActionBar`) and the
/// Chats list (`ChatListRow`). A line the spec adds and no view draws yet is a `Text` in `TypeScale.meta` with the
/// tone of the real line beside it. Synthetic data only; no production view or model is changed.
extension ScreenshotTourTests {
    func testTheAOHPhase1MockShots() async throws {
        guard let path = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_DIR"],
              ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_ONLY"] == "aoh-phase1" else {
            throw XCTSkip("Only with make mobile-shots SHOTS_ONLY=aoh-phase1")
        }
        let dir = URL(fileURLWithPath: path, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let suite = "aoh-phase1-mocks-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        addTeardownBlock { defaults.removePersistentDomain(forName: suite) }
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        let root = try AppRoot.demo(env, defaults: defaults)
        let host = ScreenshotHost(directory: dir, env: root.env, linking: root.linking)
        let frames = AOHPhase1Shots.frames
        for (name, view) in frames {
            try await host.captureThree(name, view)
        }
        let written = try FileManager.default.contentsOfDirectory(atPath: path)
            .filter { name in frames.contains { name.hasPrefix($0.0 + "-") } && name.hasSuffix(".png") }
        XCTAssertEqual(written.count, 3 * frames.count)
    }
}

@MainActor
private enum AOHPhase1Shots {
    static let now = Date()
    static let hub = "Work Mac"
    static let aoh = "Pi at home"
    static let macLastSeen = now.addingTimeInterval(-2 * 3_600)
    static let asleep = MacChipState.asleep(lastSeen: macLastSeen)

    // MARK: - The spec's phone copy (§4, §5)

    static let keeping = "Always-on host is keeping things going"
    static let away = "The always-on host is away · last seen 25 min ago"
    static let needsYou = "The always-on host needs you"
    static let reasons = [
        "It needs an API key", "Its AI sign-in expired", "Its clock is off", "It needs an update",
        "An account waits for a sign-in on it", "Its relay account refused it", "Its background AI is paused",
        "It lost access to the workspace"
    ]
    static let catchingUp = "The always-on host is catching up"
    static let listLine = "Always-on host: \(aoh) · keeping things going"
    static let reseedLine = "The always-on host is catching up — new items may come in late."
    static let keyLine = "Newer items are waiting for the always-on host."
    static let chatsLine = "The always-on host keeps the Inbox and the briefing going."
    static let removed = "Removed from the workspace"
    static let forget = "Forget"
    static let signInLine = "Sign in on the always-on host from Watchtower on your tower: Settings → Mobile."

    static var frames: [(String, AnyView)] {
        [
            ("aoh-phone-switcher", switcher()),
            ("aoh-phone-hub-list", hubList()),
            ("aoh-phone-inbox", inbox()),
            ("aoh-phone-inbox-cards", inboxCards()),
            ("aoh-phone-chats", chats()),
            ("aoh-phone-removed", removedHost())
        ]
    }

    // MARK: - §5.1 The switcher chip and its line

    static func item(
        _ id: String, _ name: String, active: Bool = false, online: Bool, heartbeat: Date?, problem: String? = nil
    ) -> HubListItem {
        HubListItem(
            id: id, name: name, flavor: nil, online: online, offlineDays: online ? nil : 0, openAsks: 0, isActive: active,
            removedByMac: false, unopened: false, canForget: false, problem: problem, lastHeartbeat: heartbeat
        )
    }

    static var work: HubListItem { item("w", hub, active: true, online: false, heartbeat: macLastSeen) }

    /// The chip as the screens draw it (one workspace: no ▾), with the §5.1 line under it.
    static func chip(_ lines: [(String, PhoneTone)]) -> AnyView {
        AnyView(VStack(alignment: .leading, spacing: Spacing.tight) {
            HubSwitcherChipView(model: HubSwitcherChipModel(name: hub, state: asleep, items: [work], now: now))
            ForEach(lines.indices, id: \.self) { index in
                Text(lines[index].0)
                    .font(TypeScale.meta)
                    .foregroundStyle(lines[index].1.color)
                    .fixedSize(horizontal: false, vertical: true)
            }
        })
    }

    static func switcher() -> AnyView {
        page(header: "The switcher chip (§5.1)", [
            card("The host holds the lease, online", chip([(keeping, .secondary)])),
            card("The host holds the lease, heartbeat older than 5 min", chip([(away, .secondary)])),
            card("The host needs you (aoh_reason llm_route_refused)", chip([(needsYou, .waitingForYou), (reasons[0], .waitingForYou)])),
            card("The host is copying the workspace again (reseeding)", chip([(catchingUp, .secondary)])),
            card("No host, or the host in standby", chip([])),
            card("Every reason's second line", AnyView(VStack(alignment: .leading, spacing: Spacing.tight) {
                ForEach(reasons, id: \.self) {
                    Text($0).font(TypeScale.meta).foregroundStyle(PhoneTone.waitingForYou.color)
                }
            }))
        ])
    }

    // MARK: - §5.1 The hub list sheet

    static func hubList() -> AnyView {
        let rows = [
            item("w", hub, active: true, online: false, heartbeat: macLastSeen, problem: listLine),
            item("h", "Home Mac", online: true, heartbeat: now)
        ].map { HubSwitcherRowModel($0, now: now) }
        return AnyView(HubListSheetContent(rows: rows, add: .hidden) { _ in }.background(Color(uiColor: .systemBackground)))
    }

    // MARK: - §5.2 The Inbox's status lines

    /// The card rows of `feed`'s Inbox list (`InboxPhoneList`, drawn as `InboxTabView.swipeRow` draws them), with the
    /// header of the section each stands under.
    static func listRows(_ feed: Feed, _ ids: [String]) -> some View {
        let list = InboxPhoneList(
            feed: feed, filter: .all, hidden: InboxHiddenRows(), now: now, expanding: [], earlierFolded: false, olderOpen: false
        )
        return VStack(alignment: .leading, spacing: 0) {
            ForEach(list.sections) { section in
                let rows = section.items.compactMap { item -> InboxPhoneRow? in
                    if case let .row(row) = item, row.entry.refKey == nil, ids.contains(row.entry.cardID) { return row }
                    return nil
                }
                if !rows.isEmpty {
                    SectionHeader(section.title, count: section.count, tone: section.tone)
                    ForEach(rows) { row in
                        PhoneStateRow(icon: row.icon, title: row.title, metaItems: row.metaItems, time: row.time, detail: row.detail)
                    }
                }
            }
        }
    }

    static func rows(_ ids: [String]) -> some View {
        listRows(DemoSeed.Inbox.feed(now: now), ids)
    }

    /// The Inbox root's top (`InboxRootScreen`): the chip with its line, the status line where the "as of" line
    /// stands, then the root's rows.
    static func inboxTop(chipLine: String, status: String) -> AnyView {
        AnyView(VStack(alignment: .leading, spacing: Spacing.small) {
            chip([(chipLine, .secondary)])
            Text(status)
                .font(TypeScale.meta)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            rows([DemoSeed.Inbox.roundup, DemoSeed.Inbox.tracks, DemoSeed.Inbox.ideas])
        })
    }

    static func inbox() -> AnyView {
        page(header: InboxPhoneText.tabTitle, [
            card("Reseeding: the status line at the top", inboxTop(chipLine: catchingUp, status: reseedLine)),
            card("Waiting for a key (Task 34)", inboxTop(chipLine: keeping, status: keyLine))
        ])
    }

    // MARK: - §4 Inbox items from the host

    static func model(_ card: InboxCard) -> InboxCardModel {
        InboxCardModel(card: card, platform: .phone, grants: .all, blocksReadable: true, now: now)
    }

    static func hostCard(_ id: String, title: String, automation: String, body: [String]) -> InboxCard {
        DemoSeed.Inbox.card(
            id, DemoSeed.Inbox.rootID, .artifact, title, source: automation, at: now.addingTimeInterval(-600), unread: true,
            automation: CardAutomation(id: 31, name: automation, builtinID: "", runID: 7),
            blocks: body.map { ["type": "text", "markdown": $0] }, preview: body.first ?? ""
        )
    }

    /// The demo feed with `card` added, for the list's row of it.
    static func feed(with card: InboxCard) -> Feed {
        var feed = DemoSeed.Inbox.feed(now: now)
        feed.cards.append(card)
        return feed
    }

    /// The card as the list shows it, then opened: the header line, its blocks, the phone's own line, and the
    /// card's Done and Dismiss bar (`InboxCardDetailView.decisionBar`).
    static func inboxCard(_ card: InboxCard, line: String? = nil, macOnly: String? = nil) -> AnyView {
        let model = model(card)
        let document: ArtifactDocument? = if case let .document(document) = InboxCardDocument.decode(card) { document } else { nil }
        return AnyView(VStack(alignment: .leading, spacing: Spacing.small) {
            listRows(feed(with: model.card), [model.card.id])
            VStack(alignment: .leading, spacing: Spacing.small) {
                Text(InboxCardHeader(model, now: now).line)
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.large)
                if let document {
                    PhoneArtifactView(document: document, onRef: { _ in }, onAction: { _ in })
                }
                if let macOnly {
                    Button(InboxPhoneText.macOnlyLabel(macOnly)) {}
                        .font(TypeScale.rowTitle)
                        .disabled(true)
                        .padding(.horizontal, Spacing.large)
                }
                if let line {
                    Text(line)
                        .font(TypeScale.meta)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .padding(.horizontal, Spacing.large)
                }
                PrimaryActionBar(
                    primary: BarAction(title: InboxText.done) {},
                    secondary: BarAction(title: InboxText.dismiss) {}
                )
            }
            .padding(.top, Spacing.small)
            .overlay(alignment: .top) { Divider() }
        })
    }

    static func inboxCards() -> AnyView {
        page(header: InboxPhoneText.tabTitle, [
            card("outcome_unknown: in the list, then opened", inboxCard(hostCard(
                "aoh-unknown", title: "Check: Slack post — Release notes", automation: "Release notes",
                body: ["Watchtower could not tell whether this was sent — check and mark it.", "#release in acme"]
            ))),
            card("connection_unavailable: in the list, then opened", inboxCard(hostCard(
                "aoh-connection", title: "Linear is not signed in on the always-on host", automation: "Release notes",
                body: ["Release notes ran on the always-on host and could not reach Linear."]
            ), line: signInLine, macOnly: "Sign In on the Always-on Host"))
        ])
    }

    // MARK: - §5.3 Chats while the host holds the lease

    /// The Chats tab's list screen (`ChatsTabView.listScreen`) with the held list: the chip, today's away line
    /// followed by the host's sentence, the rows; no New chat button in the toolbar.
    static func chats() -> AnyView {
        let sections = ChatListSections(DemoSeed.Chat.asleepList(now: now).conversations, now: now)
        return AnyView(NavigationStack {
            List {
                chip([(keeping, .secondary)]).macsListRow()
                SearchField(prompt: ChatsTabView.searchPrompt, query: .constant("")).macsListRow()
                Text("\(ChatText.asleep(.mac)) \(chatsLine)")
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
                    .frame(maxWidth: .infinity)
                    .macsListRow()
                ForEach(sections.sections) { section in
                    Section {
                        ForEach(section.conversations) { conversation in
                            ChatListRow(content: ChatListRowContent(conversation, now: now)).macsListRow()
                        }
                    } header: {
                        SectionHeader(section.title)
                            .listRowInsets(EdgeInsets(top: 0, leading: Spacing.medium, bottom: 0, trailing: Spacing.medium))
                    }
                }
            }
            .macsList()
            .listSectionSpacing(0)
            .environment(\.defaultMinListRowHeight, 0)
        })
    }

    // MARK: - §5.4 The removed host's entry

    /// The removed host's row: `HubListRow`'s layout with the spec's status, no dot and the host icon Task 31 adds
    /// (`HubListRow` names only "Removed this phone" and always draws a laptop).
    static var removedRow: some View {
        FlatRow(icon: .symbol("server.rack", tone: .secondary), title: aoh, titleLineLimit: 1, insets: EdgeInsets()) {
            Text(removed)
        }
    }

    /// Settings → Towers (`MacsView.list`): the workspace's tower, then the removed host's entry; below, the same
    /// entry swiped open on its one action, Forget (the row's swipe action, as today).
    static func removedHost() -> AnyView {
        AnyView(NavigationStack {
            List {
                Section {
                    HubListRow(item: work).macsListRow()
                    removedRow
                        .padding(RowInsets.flat)
                        .listRowInsets(EdgeInsets())
                        .listRowBackground(Color.clear)
                        .listRowSeparator(.hidden)
                }
                Section("Swiped open") {
                    SwipeRow(trailing: [SwipeAction(title: forget, tone: .red) {}], revealed: .trailing) {
                        removedRow.padding(RowInsets.flat)
                    }
                    .listRowInsets(EdgeInsets()).listRowBackground(Color.clear).listRowSeparator(.hidden)
                }
            }
            .macsList()
            .navigationTitle(TowerText.pluralTitle)
        })
    }

    // MARK: - The page and the card

    static func page(header: String, _ cards: [AnyView]) -> AnyView {
        AnyView(ScrollView {
            VStack(alignment: .leading, spacing: Spacing.medium) {
                Text(header).font(TypeScale.rowEmphasis)
                ForEach(Array(cards.enumerated()), id: \.offset) { $0.element }
            }
            .padding(Spacing.large)
            .frame(maxWidth: .infinity, alignment: .topLeading)
        }
        .background(Color(uiColor: .systemBackground)))
    }

    static func card(_ label: String, _ content: AnyView) -> AnyView {
        AnyView(VStack(alignment: .leading, spacing: Spacing.small) {
            Text(label).font(TypeScale.meta).foregroundStyle(.secondary)
            content
        })
    }
}
