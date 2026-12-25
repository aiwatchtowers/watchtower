import SwiftUI

/// Settings → Macs (multi-hub spec §5.6): the linked Macs in order, reordered
/// with Edit, each Unlinked or Forgotten (`MacsModel.action`) from its swipe
/// action or context menu; Add Mac at the bottom as in the switcher.
struct MacsView: View {
    @Environment(AppEnvironment.self) private var env
    @Environment(LinkingViewModel.self) private var linking
    /// False once the owner left Towers (popped, not a push from it): a Deleted card seen here ends (E5).
    @Environment(\.isPresented) private var isPresented
    /// The Mac the owner is asked about, and what is asked.
    @State private var asking: MacsModel.Ask?
    /// The finishing link whose Cancel is being confirmed.
    @State private var cancelling: MacsModel.FinishingRow?
    /// The finishing link whose Manage Macs is open.
    @State private var managing: MacsModel.FinishingRow?

    /// `cancelling`: a finishing link's Cancel confirmation already open (the screenshot tour's frame).
    /// Opened once the screen is on (an alert set before it has a window is not presented).
    private let initialCancel: MacsModel.FinishingRow?
    /// A card to show in place of the environment's (the screenshot tour's frames); its actions do nothing.
    private let cardOverride: RelayCardModel?
    /// The subscription screen is pushed: the card's `.openSubscription` and `.restore` end here.
    @State private var showsSubscription = false
    /// The deletion's confirmation already open, over these Macs (the screenshot tour's D2).
    private let initialDeletion: (unlinked: [String], onICloud: [String])?

    init(
        cancelling: MacsModel.FinishingRow? = nil,
        card: RelayCardModel? = nil,
        confirmingDeletion: (unlinked: [String], onICloud: [String])? = nil
    ) {
        initialCancel = cancelling
        cardOverride = card
        initialDeletion = confirmingDeletion
    }

    /// The card over the center and the deletion (#3349). `hasIdentity`: the phone holds a relay key (a locked Keychain
    /// reads as none: no row until it opens).
    static func relayCard(
        availability: RelayAvailability,
        center: RelayAccountCenter?,
        deletion: RelayAccountDeletion?,
        hasIdentity: Bool,
        subscription: StoreKitSubscription
    ) -> RelayCardModel? {
        guard let center else { return nil }
        return RelayCardModel(
            availability: availability, phase: center.phase, unconfirmedPurchase: center.unconfirmed != nil,
            deletion: deletion?.state ?? .idle, hasIdentity: hasIdentity, subscription: subscription,
            noAnswer: center.readNoAnswer
        )
    }

    var body: some View {
        // Online turns offline by the clock alone.
        TimelineView(.periodic(from: .now, by: 30)) { context in
            list(env.hubListItems(linking.links, unreadable: linking.unreadableHubIDs, now: context.date))
        }
        .pushedTitle("Towers")
        .navigationDestination(isPresented: $showsSubscription) { RelaySubscriptionView() }
        .toolbar {
            if linking.links.count > 1 {
                ToolbarItem(placement: .primaryAction) { EditButton() }
            }
        }
        .confirmationDialog(
            asking?.title ?? "", isPresented: Binding(get: { asking != nil }, set: { if !$0 { asking = nil } }),
            titleVisibility: .visible, presenting: asking
        ) { ask in
            Button(ask.button, role: .destructive) {
                Task {
                    switch ask.action {
                    case .unlink: await linking.unlink(ask.hubID)
                    case .forget: await linking.forget(ask.hubID)
                    }
                }
            }
        } message: { ask in
            Text(ask.message)
        }
        // An alert: both Cancel Link and Keep Trying show at every width (mockup 7.4).
        .alert(
            cancelling.map { MacsModel.cancelQuestion($0.name) } ?? "",
            isPresented: Binding(get: { cancelling != nil }, set: { if !$0 { cancelling = nil } }),
            presenting: cancelling
        ) { row in
            Button(MacsModel.cancelLink, role: .destructive) {
                Task { await linking.cancelPromoted(row.id) }
            }
            Button(MacsModel.keepTrying, role: .cancel) {}
        }
        .task {
            if let initialCancel { cancelling = initialCancel }
        }
        // The owner left Towers (not a push from it): a Deleted card seen here ends (`cardScreenLeft`).
        .onChange(of: isPresented) { _, presented in
            if !presented { env.relayDeletion?.cardScreenLeft() }
        }
        .onDisappear {
            if !isPresented { env.relayDeletion?.cardScreenLeft() }
        }
        .sheet(item: $managing) { row in
            RelaySlotsView { managing = nil; linking.closeSlots() }
                .task { await linking.manageSlots(for: row.id) }
        }
        // The link's slots screen ended by itself: a removal let the link go on, or the account's wipe took it.
        .onChange(of: linking.relaySlots.finishing) { _, finishing in
            if finishing == nil { managing = nil }
        }
    }

    private func list(_ items: [HubListItem]) -> some View {
        let canAdd = HubListModel.canAddMac(rows: linking.links, unreadable: linking.unreadableHubIDs)
        return List {
            Section {
                ForEach(items) { item in
                    macRow(item)
                        .macsListRow()
                        .swipeActions(edge: .trailing) { actions(item) }
                        .contextMenu { actions(item) }
                }
                .onMove { source, destination in
                    move(items, from: source, to: destination)
                }
                .moveDisabled(linking.isBusy)
                ForEach(MacsModel.finishingRows(
                    linking.promotedLinks, running: linking.resumer.running, failed: linking.resumer.failed
                )) { row in
                    FinishingLinkRow(row: row) { action in
                        switch action {
                        case .manageMacs: managing = row
                        case .tryAgain: Task { await linking.tryAgain(row.id) }
                        case .cancel: cancelling = row
                        }
                    }
                    .macsListRow()
                }
            }
            if Self.offersAdd(backend: env.backend) {
                Section {
                    Button {
                        linking.startScan()
                    } label: {
                        Label("Add tower", systemImage: "qrcode.viewfinder")
                    }
                    .buttonStyle(SecondaryActionStyle())
                    .disabled(!canAdd || linking.isBusy)
                    .macsListRow()
                    if !canAdd {
                        Text("You can link up to \(HubRegistry.limit) towers")
                            .font(TypeScale.meta)
                            .foregroundStyle(.secondary)
                            .macsListRow()
                    }
                }
            }
            // The Relay card: only while the relay is available and its account center was built (never on a dark build).
            Section {
                RelayAccountCard(
                    onboarding: false, override: cardOverride, initialDeletion: initialDeletion,
                    showsSubscription: $showsSubscription
                )
                .macsListRow()
            }
        }
        .macsList()
    }

    /// A row opens its Mac's screen only with an available relay and a built account center (never on a dark build, whose
    /// list is today's), and only for a linked Mac whose session runs: the screen exists for nothing else. Never for a
    /// demo Mac: the tour shows the Relay card but its Macs stay on iCloud (#3353).
    static func opensDetail(account: RelayAccountCenter?, availability: RelayAvailability, row: HubRow?, session: HubSession?) -> Bool {
        guard account != nil, case .available = availability, row?.state == .linked, let session else { return false }
        return session.backend != .inMemoryDemo
    }

    @ViewBuilder private func macRow(_ item: HubListItem) -> some View {
        let row = linking.links.first { $0.hubID == item.id }
        if Self.opensDetail(account: env.relayAccount, availability: env.relay.availability, row: row, session: env.session(item.id)) {
            NavigationLink {
                MacDetailView(hubID: item.id)
            } label: {
                HubListRow(item: item)
            }
        } else {
            HubListRow(item: item)
        }
    }

    /// The demo has no link to end: only a live build offers Unlink and
    /// Forget; reorder stays in both.
    static func offersRemoval(backend: SessionBackend) -> Bool {
        backend != .inMemoryDemo
    }

    /// Nor a link to make: a scan in the demo would run the real link flow
    /// against the owner's iCloud (the signed build's tour, #174) before
    /// failing, so only a live build offers Add Mac.
    static func offersAdd(backend: SessionBackend) -> Bool {
        backend != .inMemoryDemo
    }

    /// The row's one destructive action (`MacsModel.action`).
    @ViewBuilder private func actions(_ item: HubListItem) -> some View {
        if Self.offersRemoval(backend: env.backend) {
            let action = MacsModel.action(for: item)
            Button(action == .unlink ? "Unlink" : "Forget", role: .destructive) {
                asking = MacsModel.Ask(action: action, item: item)
            }
            .disabled(linking.isBusy)
        }
    }

    /// `List.onMove`'s offsets become the registry's index of the moved Mac
    /// (`MacsModel.registryMove`).
    private func move(_ items: [HubListItem], from source: IndexSet, to destination: Int) {
        guard let move = MacsModel.registryMove(items, from: source, to: destination) else { return }
        linking.moveHub(move.hubID, to: move.index)
    }
}

/// A confirmed Relay link still finishing (mockup 7.4): its line, a spinner while an attempt runs, and its
/// actions (Manage Macs, Try Again, Cancel) as quiet buttons. Never a blocking screen.
struct FinishingLinkRow: View {
    let row: MacsModel.FinishingRow
    let act: (MacsModel.FinishingRow.Action) -> Void

    var body: some View {
        FlatRow(icon: .symbol("laptopcomputer", tone: .secondary), title: row.name, titleLineLimit: 1, insets: EdgeInsets()) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(row.line)
                    .lineLimit(nil)
                    .fixedSize(horizontal: false, vertical: true)
                if let note = row.note {
                    Text(note)
                }
                if !row.actions.isEmpty {
                    // One line when it fits; stacked at the larger text sizes.
                    ViewThatFits(in: .horizontal) {
                        HStack(spacing: Spacing.regular) { actionButtons }
                        VStack(alignment: .leading, spacing: Spacing.regular) { actionButtons }
                    }
                    .padding(.top, Spacing.tight)
                }
            }
        } trailing: {
            if row.showsProgress {
                ProgressView()
            }
        }
    }

    private var actionButtons: some View {
        ForEach(row.actions, id: \.title) { action in
            Button(action.title) { act(action) }
                .buttonStyle(BannerButtonStyle())
        }
    }
}

/// No hub on screen while the registry still holds Macs, none of which
/// opens (`AppRoot.showsUnopenedMacs`, #222): at launch, or after the last
/// Mac that opened went. Each is listed with its problem and **Forget**;
/// **Try Again** builds their sessions again (`AppRoot.reopenHubs`), and
/// **Add Mac** scans while a place is free. Forgetting the last one leaves
/// Welcome. Under them, Welcome's Relay card (#3349): Delete Relay Account
/// stays reachable when no saved Mac opens.
struct UnopenedMacsView: View {
    @Environment(AppEnvironment.self) private var env
    @Environment(LinkingViewModel.self) private var linking
    let retry: @MainActor () async -> Void
    /// A card to show in place of the environment's (a test's); its actions do nothing.
    private let cardOverride: RelayCardModel?
    @State private var asking: MacsModel.Ask?
    @State private var retrying = false
    /// The card's `.openSubscription` and `.restore` push the subscription screen.
    @State private var showsSubscription = false

    init(card: RelayCardModel? = nil, retry: @escaping @MainActor () async -> Void) {
        cardOverride = card
        self.retry = retry
    }

    var body: some View {
        let items = env.hubListItems(linking.links, unreadable: linking.unreadableHubIDs, now: .now)
        let canAdd = HubListModel.canAddMac(rows: linking.links, unreadable: linking.unreadableHubIDs)
        NavigationStack {
            List {
                Section {
                    ForEach(items) { item in
                        HubListRow(item: item)
                            .macsListRow()
                            .swipeActions(edge: .trailing) { forget(item) }
                            .contextMenu { forget(item) }
                    }
                } header: {
                    Text("Watchtower couldn't open the data of these towers on this iPhone. Try again, or forget a tower and link it again.")
                        .font(TypeScale.meta)
                        .foregroundStyle(.secondary)
                        .textCase(nil)
                }
                Section {
                    Button {
                        retrying = true
                        Task {
                            await retry()
                            retrying = false
                        }
                    } label: {
                        Label("Try Again", systemImage: "arrow.clockwise")
                    }
                    .buttonStyle(ProminentActionStyle())
                    .disabled(retrying || linking.isBusy)
                    .macsListRow()
                    Button {
                        linking.startScan()
                    } label: {
                        Label("Add tower", systemImage: "qrcode.viewfinder")
                    }
                    .buttonStyle(SecondaryActionStyle())
                    .disabled(!canAdd || linking.isBusy)
                    .macsListRow()
                }
                // Welcome's rule: only while the phone holds a relay key or a deletion is not idle.
                Section {
                    RelayAccountCard(
                        onboarding: true, override: cardOverride, initialDeletion: nil,
                        showsSubscription: $showsSubscription
                    )
                    .macsListRow()
                }
            }
            .macsList()
            .navigationTitle("Towers")
            .navigationDestination(isPresented: $showsSubscription) { RelaySubscriptionView() }
        }
        // The list itself left (a Mac opened, the last one was forgotten): the Deleted card seen here goes, as on the
        // Towers screen (C8). The stack stays on screen while the subscription screen is pushed inside it.
        .onDisappear { env.relayDeletion?.cardScreenLeft() }
        .confirmationDialog(
            asking?.title ?? "", isPresented: Binding(get: { asking != nil }, set: { if !$0 { asking = nil } }),
            titleVisibility: .visible, presenting: asking
        ) { ask in
            Button(ask.button, role: .destructive) {
                Task { await linking.forget(ask.hubID) }
            }
        } message: { ask in
            Text(ask.message)
        }
    }

    /// Every unopened Mac's one action: Forget.
    private func forget(_ item: HubListItem) -> some View {
        Button("Forget", role: .destructive) {
            asking = MacsModel.Ask(action: .forget, item: item)
        }
        .disabled(linking.isBusy)
    }
}

extension View {
    /// The Macs lists' look (Settings → Macs, the switcher's sheet, the
    /// unopened Macs): flat rows on the page, no grouped fill.
    func macsList() -> some View {
        listStyle(.plain).scrollContentBackground(.hidden)
    }

    /// One row of such a list: the flat row's insets, no separator or plate.
    func macsListRow() -> some View {
        listRowInsets(RowInsets.flat).listRowBackground(Color.clear).listRowSeparator(.hidden)
    }
}

/// The Relay card (mockup S01–S06, S41, S55): the account's rows on a `SettingsCard`, then its line and the one
/// action. Texts and tones come from `RelayCardModel`.
struct RelayCardView: View {
    let card: RelayCardModel
    /// false keeps the towers row as text: the demo, and a link or unlink under way.
    var managesTowers = true
    let act: (RelayCardModel.Action) -> Void

    var body: some View {
        SettingsCard(title: RelayCardModel.sectionTitle) {
            VStack(alignment: .leading, spacing: 0) {
                if let action = card.cardAction {
                    // No link row: the rows (or the line) open the subscription.
                    Button { act(action) } label: { content.contentShape(Rectangle()) }
                        .buttonStyle(.plain)
                } else {
                    content
                }
                if let row = card.deleteRow {
                    deleteRow(row)
                }
            }
        }
    }

    /// The last row (D1), apart from the card's own press: Deleting… with a spinner while it runs (D3).
    private func deleteRow(_ row: RelayCardModel.DeleteRow) -> some View {
        let tone = card.toneUses.first { $0.element == "relay card delete row" }?.tone ?? .red
        return VStack(spacing: 0) {
            Divider()
            Button { act(.deleteAccount) } label: {
                HStack(spacing: Spacing.tight) {
                    if row.busy { ProgressView() }
                    Text(row.title)
                }
                .font(TypeScale.rowTitle)
                .foregroundStyle(tone.color)
                .frame(maxWidth: .infinity, minHeight: PhoneMetrics.minTouch, alignment: .leading)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .disabled(row.busy)
        }
    }

    private var content: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(card.rows, id: \.title) { row in
                if let action = row.action, managesTowers {
                    Button { act(action) } label: { rowLine(row, opens: true).contentShape(Rectangle()) }
                        .buttonStyle(.plain)
                } else {
                    rowLine(row, opens: card.line == nil && card.cardAction == .openSubscription)
                }
            }
            if let line = card.line {
                lineRow(line)
            }
            if let title = card.actionTitle, let action = card.action {
                Button(title) { act(action) }
                    .font(TypeScale.rowTitle)
                    .frame(maxWidth: .infinity, minHeight: PhoneMetrics.minTouch, alignment: .leading)
                    .foregroundStyle((card.actionEnabled ? PhoneTone.accent : PhoneTone.secondary).color)
                    .buttonStyle(.plain)
                    .disabled(!card.actionEnabled)
            }
        }
    }

    private func rowLine(_ row: RelayCardModel.Row, opens: Bool) -> some View {
        HStack(spacing: Spacing.medium) {
            // The value drops under the title when both do not fit (the largest text sizes).
            ViewThatFits(in: .horizontal) {
                cardRow(row, stacked: false)
                cardRow(row, stacked: true)
            }
            if opens {
                chevron
            }
        }
    }

    private var chevron: some View {
        Image(systemName: "chevron.right").font(.footnote).foregroundStyle(.tertiary).accessibilityHidden(true)
    }

    private func cardRow(_ row: RelayCardModel.Row, stacked: Bool) -> some View {
        let layout = stacked ? AnyLayout(VStackLayout(alignment: .leading, spacing: Spacing.tight)) : AnyLayout(HStackLayout())
        return layout {
            Text(row.title).font(TypeScale.rowTitle).lineLimit(stacked ? nil : 1)
            if !stacked { Spacer(minLength: Spacing.medium) }
            if let value = row.value {
                Text(value).font(.subheadline).foregroundStyle(.secondary).lineLimit(stacked ? nil : 1)
            }
        }
        .frame(maxWidth: .infinity, minHeight: PhoneMetrics.minTouch, alignment: .leading)
        .accessibilityElement(children: .combine)
    }

    private func lineRow(_ line: String) -> some View {
        let tone = card.toneUses.first { $0.element == "relay card line" }?.tone ?? .secondary
        return HStack(alignment: .firstTextBaseline, spacing: Spacing.medium) {
            Text(line)
                .font(TypeScale.meta)
                .foregroundStyle(tone.color)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
            if card.cardAction == .openSubscription {
                chevron
            }
        }
        .frame(minHeight: PhoneMetrics.minTouch, alignment: .leading)
    }
}
