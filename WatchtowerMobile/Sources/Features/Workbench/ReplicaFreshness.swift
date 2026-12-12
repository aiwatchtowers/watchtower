import SwiftUI
import WatchtowerSync

/// How old the replica the screen draws is (#1873, spec 2026-11-16-phone-stale-data-line-design):
/// nothing while the tower's data flows, else one line under the tower chip on Now and the
/// Workbench tab, e.g. "Updated 15:20 · Acme Mac is not sending updates", or, while a Mac alive by its mailbox stamp
/// is still loading (#2771), "Updated yesterday 18:02 · loading from Acme Mac".
struct ReplicaFreshness: Equatable {
    enum State: Equatable {
        /// `stuck_since` 10 min old or more: one kind does not reach the phone.
        case stuck
        /// The heartbeat is `RelayFeed.heartbeatStaleAfter` old or more: nothing does. Also a Mac alive by its mailbox
        /// stamp whose data is that old while no load moves (none running, or no page or attachment for
        /// `catchUpLimit`).
        case stale
        /// The Mac is alive (the merged stamp, #2771), its data is `RelayFeed.heartbeatStaleAfter` old or more, and the
        /// phone's load of it moved under `catchUpLimit` ago: the line says the data's age without blaming the Mac.
        case catchingUp
        /// Relay has not answered this iPhone for `RelayBannerModel.unavailableAfter` (60 s, as the Relay banner):
        /// it cannot know what the tower sends.
        case offline
    }

    /// A kind stuck this long shows: a record refused once and taken on the retry does not flash
    /// the line.
    static let stuckAfter: TimeInterval = 10 * 60
    /// How long a load may go with neither a page nor an attachment and still read as catching up (#2771): far past a
    /// healthy page (seconds) or one large attachment. Counted from `HubSession.loadProgressAt`, not the load's start,
    /// so a long tail that keeps delivering stays `catchingUp`; a held or failing load turns back to `stale`.
    static let catchUpLimit: TimeInterval = 5 * 60
    /// The three warning states' tone and glyph.
    static let warningTone = PhoneTone.red
    static let warningGlyph = "exclamationmark.arrow.circlepath"
    /// `catchingUp`'s: the phone is loading, nothing is wrong yet.
    static let loadingTone = PhoneTone.secondary
    static let loadingGlyph = "arrow.triangle.2.circlepath"

    let state: State
    let text: String

    /// nil while fresh, unlinked, or before the first heartbeat (the screen's own empty or loading
    /// state stands). Offline wins over stale, stale over catchingUp, catchingUp over stuck; stuck is judged only
    /// while the data's own stamp is fresh, so an old `stuck_since` never shows in place of catchingUp.
    /// `heartbeat` is the merged one (`ReplicaStore.heartbeat(from:store:)`): its `updatedAt` says whether the Mac is
    /// alive, its `dataUpdatedAt` how old the data is. `relayUnansweredSince` is `HubSession.relayUnansweredSince`,
    /// `loadProgressAt` `HubSession.loadProgressAt`; `showsOffline` is false on Now, whose Relay banner says it.
    init?(
        heartbeat: HeartbeatPayload?,
        linked: Bool,
        relayUnansweredSince: Date?,
        loadProgressAt: Date?,
        showsOffline: Bool = true,
        now: Date,
        calendar: Calendar = .current,
        locale: Locale = .current
    ) {
        guard linked, let heartbeat else { return nil }
        let name = TowerText.name(heartbeat.macName)
        // The data's own time, never the merged stamp: a mailbox stamp says the Mac is alive, not that its data is here.
        let published = heartbeat.lastPublishAt ?? heartbeat.dataUpdatedAt
        let state: State
        let at: Date
        let unanswered = relayUnansweredSince.map { now.timeIntervalSince($0) >= RelayBannerModel.unavailableAfter } ?? false
        if unanswered, !showsOffline {
            return nil
        } else if unanswered {
            (state, at) = (.offline, published)
        } else if !MacStatus.isOnline(lastHeartbeat: heartbeat.updatedAt, now: now) {
            (state, at) = (.stale, published)
        } else if !MacStatus.isOnline(lastHeartbeat: heartbeat.dataUpdatedAt, now: now) {
            let moving = loadProgressAt.map { now.timeIntervalSince($0) < Self.catchUpLimit } ?? false
            (state, at) = (moving ? .catchingUp : .stale, published)
        } else if let stuck = heartbeat.stuckSince, now.timeIntervalSince(stuck) >= Self.stuckAfter {
            (state, at) = (.stuck, stuck)
        } else {
            return nil
        }
        self.state = state
        let updated = "Updated \(Self.clock(at, now: now, calendar: calendar, locale: locale))"
        text = switch state {
        case .stuck: "\(updated) · \(name) is not sending some updates"
        case .stale: "\(updated) · \(name) is not sending updates"
        case .catchingUp: "\(updated) · loading from \(name)"
        case .offline: "\(updated) · this iPhone can't reach Relay"
        }
    }

    var tone: PhoneTone {
        state == .catchingUp ? Self.loadingTone : Self.warningTone
    }

    var glyph: String {
        state == .catchingUp ? Self.loadingGlyph : Self.warningGlyph
    }

    var toneUse: ToneUse {
        ToneUse(element: "replica freshness line", tone: tone, role: .status)
    }

    /// "15:20" today, "yesterday 15:20", "14 Nov, 15:20" earlier, in the calendar's time zone and
    /// the locale's clock.
    static func clock(_ date: Date, now: Date, calendar: Calendar, locale: Locale) -> String {
        let time = date.formatted(
            Date.FormatStyle(date: .omitted, time: .shortened, locale: locale, calendar: calendar, timeZone: calendar.timeZone))
        if calendar.isDate(date, inSameDayAs: now) { return time }
        if let yesterday = calendar.date(byAdding: .day, value: -1, to: now), calendar.isDate(date, inSameDayAs: yesterday) {
            return "yesterday \(time)"
        }
        let day = date.formatted(
            Date.FormatStyle(locale: locale, calendar: calendar, timeZone: calendar.timeZone).month(.abbreviated).day())
        return "\(day), \(time)"
    }
}

/// The line itself: the glyph and the text in the model's tone, `.caption`. Empty while fresh.
///
/// `inset` is its side padding; nothing is drawn (no padding, no stack spacing) while fresh.
///
///     ReplicaFreshnessLine(now: context.date)
struct ReplicaFreshnessLine: View {
    @Environment(AppEnvironment.self) private var env
    let now: Date
    var inset: CGFloat = 0
    var showsOffline = true

    var body: some View {
        if let model = ReplicaFreshness(
            heartbeat: env.workbenchReplica.snapshot.heartbeat, linked: env.linkedDevice != nil,
            relayUnansweredSince: env.activeSession.relayUnansweredSince, loadProgressAt: env.activeSession.loadProgressAt,
            showsOffline: showsOffline, now: now
        ) {
            ReplicaFreshnessText(model: model)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.horizontal, inset)
        }
    }
}

/// The line's drawing, apart so the screenshot tour can draw a given state.
struct ReplicaFreshnessText: View {
    let model: ReplicaFreshness

    var body: some View {
        Label {
            Text(model.text)
        } icon: {
            Image(systemName: model.glyph)
        }
        .font(TypeScale.meta)
        .foregroundStyle(model.tone.color)
        .padding(.vertical, Spacing.small)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(model.text)
    }
}
