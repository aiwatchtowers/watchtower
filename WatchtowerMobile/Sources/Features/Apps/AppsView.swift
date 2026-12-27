import SwiftUI

/// The Apps tab (three tabs spec §3): its own stack, the header row (§4), a link per tile — Calendar, Recordings, Towers, Settings, Usage — and
/// every screen they push: the agenda's event and recap, Settings → Towers → a hub.
struct AppsView: View {
    @Environment(AppEnvironment.self) private var env
    @Environment(LinkingViewModel.self) private var linking
    /// The screenshot tour's fixed clock for the meeting card and the tiles (a daytime moment, so no frame depends on
    /// the wall clock); nil reads the 30 s tick.
    private let calendarNow: Date?

    init(calendarNow: Date? = nil) {
        self.calendarNow = calendarNow
    }

    var body: some View {
        @Bindable var navigation = env.navigation
        NavigationStack(path: $navigation.appsPath) {
            TimelineView(.periodic(from: .now, by: 30)) { context in
                content(AppsModel(
                    events: env.calendarReplica.snapshot.events, transcripts: env.calendarReplica.snapshot.transcripts,
                    seen: env.recordingsSeen.value, linkedCount: AppsModel.towersCount(links: linking.links, unreadable: linking.unreadableHubIDs),
                    now: calendarNow ?? context.date, calendar: .current,
                    usage: env.usageReplica.snapshot, usageContext: env.usageContext(now: context.date)
                ), now: context.date)
            }
            .tabRoot()
            .hubSwitcher()
            // Each destination carries its own `ScreenID` (the hosted Apps stack test reads it).
            .navigationDestination(for: AppsRoute.self) { route in
                switch route {
                case .calendar: AgendaScreen().accessibilityIdentifier(ScreenID.agenda)
                case .recordings: RecordingsListView().accessibilityIdentifier(ScreenID.recordings)
                case .macs: MacsView().accessibilityIdentifier(ScreenID.macs)
                case .settings: SettingsView().accessibilityIdentifier(ScreenID.settings)
                case .usage: UsageScreen().accessibilityIdentifier(ScreenID.usage)
                }
            }
            .navigationDestination(for: MacDetailRoute.self) { MacDetailView(hubID: $0.hubID).accessibilityIdentifier(ScreenID.macDetail) }
            // The agenda's Recordings button, its events (`CalendarRoute.event`), and an event's Open recap. Nothing
            // pushes a bare event id here: the Apps meeting card is not a link.
            .navigationDestination(for: CalendarRoute.self) { NowStackDestination(screen: .calendar($0), replica: env.workbenchReplica) }
        }
    }

    /// The header row first in the scroll view, as on the other tab roots, then the meeting card and the tiles.
    private func content(_ model: AppsModel, now: Date) -> some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.medium) {
                TabHeaderRow(now: now, showsFreshness: false)
                    .padding(.top, RowInsets.flat.top)
                if let meeting = model.meeting {
                    meetingCard(meeting, range: model.meetingRange)
                }
                LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: Spacing.medium), count: 2), spacing: Spacing.medium) {
                    ForEach(model.tiles, id: \.route) { tile in
                        NavigationLink(value: tile.route) { tileView(tile) }
                            .buttonStyle(.plain)
                    }
                }
            }
            .padding(.horizontal, Spacing.large)
        }
    }

    private func meetingCard(_ card: NextMeetingCardModel, range: String?) -> some View {
        HStack(spacing: Spacing.medium) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text([card.row.title, card.row.detail].compactMap { $0 }.joined(separator: " · "))
                    .font(TypeScale.rowEmphasis)
                    .lineLimit(2)
                if let range {
                    Text(range).font(TypeScale.meta).foregroundStyle(.secondary)
                }
            }
            Spacer(minLength: 0)
            if card.showsRecord {
                MeetingRecordButton(card: card)
            }
        }
        .card()
    }

    private func tileView(_ tile: AppsTile) -> some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Image(systemName: tile.systemImage)
                .font(.title)
                .foregroundStyle(tile.tone.color)
            Spacer(minLength: 0)
            Text(tile.title).font(TypeScale.rowEmphasis)
            Text(tile.subtitle).font(TypeScale.meta).foregroundStyle(tile.subtitleTone.color).lineLimit(2)
        }
        .frame(maxWidth: .infinity, minHeight: 112, alignment: .leading)
        .card(padding: EdgeInsets(top: Spacing.large, leading: Spacing.large, bottom: Spacing.large, trailing: Spacing.large))
        .overlay(alignment: .topTrailing) {
            if let badge = tile.badge {
                Text(badge)
                    .font(TypeScale.badge)
                    .foregroundStyle(.white)
                    .padding(.horizontal, Spacing.regular)
                    .padding(.vertical, Spacing.tight)
                    .background(PhoneTone.accent.color, in: Capsule())
                    .padding(Spacing.medium)
            }
        }
        .accessibilityElement(children: .combine)
    }
}
