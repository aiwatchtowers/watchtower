import SwiftUI

/// The Apps tab (three tabs spec §3): its own stack, the header row (§4), a link per tile — Calendar, Recordings, Towers, Settings — and
/// every screen they push: the agenda's event and recap, Settings → Towers → a hub.
struct AppsView: View {
    @Environment(AppEnvironment.self) private var env

    var body: some View {
        @Bindable var navigation = env.navigation
        NavigationStack(path: $navigation.appsPath) {
            TimelineView(.periodic(from: .now, by: 30)) { context in
                content(AppsModel(
                    events: env.calendarReplica.snapshot.events, transcripts: env.calendarReplica.snapshot.transcripts,
                    seen: env.recordingsSeen.value, linkedCount: env.linkedHubIDs.count, now: context.date, calendar: .current
                ))
            }
            // The header row over the content, on the content's background: the content scrolls under it.
            .safeAreaInset(edge: .top, spacing: 0) {
                TimelineView(.periodic(from: .now, by: 30)) { context in
                    TabHeaderRow(now: context.date, showsFreshness: false)
                }
                .padding(.horizontal, Spacing.large)
                .background(Color(.systemGroupedBackground))
            }
            .tabRoot()
            .hubSwitcher()
            .navigationDestination(for: AppsRoute.self) { route in
                switch route {
                case .calendar: AgendaScreen()
                case .recordings: RecordingsListView()
                case .macs: MacsView()
                case .settings: SettingsView()
                }
            }
            .navigationDestination(for: MacDetailRoute.self) { MacDetailView(hubID: $0.hubID) }
            // The agenda's Recordings button, its events, and an event's Open recap.
            .navigationDestination(for: CalendarRoute.self) { NowStackDestination(screen: .calendar($0), replica: env.workbenchReplica) }
            .navigationDestination(for: String.self) { NowStackDestination(screen: .event($0), replica: env.workbenchReplica) }
        }
    }

    private func content(_ model: AppsModel) -> some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.medium) {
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
            Text(tile.subtitle).font(TypeScale.meta).foregroundStyle(.secondary).lineLimit(2)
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
