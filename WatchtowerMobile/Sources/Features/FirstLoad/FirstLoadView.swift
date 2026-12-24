import SwiftUI
import UIKit

/// The first sync after linking (#3549): the last screen of the link flow, up until the tower's data is here or the
/// owner opens the app. It draws the session's `firstLoad` and closes itself once that is nil; it starts no fetch but
/// the owner's Try again.
struct FirstLoadView: View {
    @Environment(LinkingViewModel.self) private var linking
    @Environment(AppEnvironment.self) private var env
    @Environment(\.scenePhase) private var scenePhase
    let macName: String
    let hubID: String?
    var sleep: @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) }
    var idleTimer: any IdleTimerControlling = UIApplication.shared

    @State private var hadLoad = false
    @State private var isVisible = false

    /// How long "Linked to …" stays when nothing is left to load.
    private static let linkedPause: Duration = .seconds(1)

    private enum Stage {
        case loading, nothing, towerGone
    }

    private var session: HubSession? { hubID.flatMap { env.session($0) } }

    private var stage: Stage {
        guard let session else { return .towerGone }
        return session.firstLoad == nil ? .nothing : .loading
    }

    /// Data is on its way in front of the owner: the phone does not lock itself.
    private var keepsAwake: Bool {
        guard isVisible, scenePhase == .active else { return false }
        switch session?.firstLoad?.phase {
        case .loading, .slow: return true
        case .stopped, .gap, nil: return false
        }
    }

    var body: some View {
        FirstLoadContent(
            macName: macName, progress: session?.firstLoad,
            retry: { Task { await session?.retryFirstLoad() } },
            openNow: {
                session?.openFirstLoadEarly()
                close()
            },
            openInbox: {
                session?.finishFirstLoad()
                close()
            }
        )
        .onAppear {
            isVisible = true
            Task { await linking.askForNotifications() }
        }
        .onDisappear {
            isVisible = false
            idleTimer.isIdleTimerDisabled = false
        }
        .onChange(of: keepsAwake) { _, awake in idleTimer.isIdleTimerDisabled = awake }
        .task(id: stage) { await follow(stage) }
    }

    private func follow(_ stage: Stage) async {
        switch stage {
        case .loading:
            hadLoad = true
        case .towerGone:
            close()
        case .nothing:
            if !hadLoad {
                do {
                    try await sleep(Self.linkedPause)
                } catch {
                    // The load appeared after all, or the screen went.
                    return
                }
                // The same for a sleep that ended as it was cancelled.
                guard !Task.isCancelled else { return }
            }
            close()
        }
    }

    /// On a task of its own: the view's ends as the phase leaves `.linked`, before the Inbox opens.
    /// By the time it runs another tower's screen may be up, so it names its own.
    private func close() {
        Task { await linking.finish(hubID: hubID) }
    }
}

/// The first sync's drawing (mockup `phone-first-sync`): the head, the bar, a row per section, one line and the
/// actions at the bottom. Text that does not fit scrolls. With no progress, only "Linked to …".
struct FirstLoadContent: View {
    @Environment(\.locale) private var locale
    let macName: String
    let progress: FirstLoadProgress?
    let retry: () -> Void
    let openNow: () -> Void
    let openInbox: () -> Void

    var body: some View {
        ViewThatFits(in: .vertical) {
            content(spaced: true)
            ScrollView {
                content(spaced: false)
            }
        }
    }

    private func content(spaced: Bool) -> some View {
        VStack(spacing: Spacing.page) {
            if spaced { Spacer(minLength: 0) }
            head
            if let progress {
                bar(progress)
                VStack(alignment: .leading, spacing: 0) {
                    ForEach(progress.rows, id: \.section) { row in
                        FirstLoadRowView(row: row, mark: FirstLoadRowMark(row, in: progress))
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            if spaced { Spacer(minLength: 0) }
            if let progress {
                VStack(spacing: Spacing.medium) {
                    foot(progress)
                    actions(progress)
                }
            }
        }
        .frame(maxWidth: .infinity)
        .padding(.horizontal, Spacing.page)
        .padding(.vertical, Spacing.large)
    }

    // MARK: - The head

    private var hasStopped: Bool {
        if case .stopped = progress?.phase { true } else { false }
    }

    private var title: String {
        switch progress?.phase {
        case .stopped(offline: true): "No internet connection"
        case .stopped(offline: false): "Couldn't load your data"
        case .loading, .slow, .gap, nil: "Linked to \(TowerText.name(macName))"
        }
    }

    private var detail: String? {
        switch progress?.phase {
        case .loading, .slow: "Getting your data from the tower"
        case .stopped:
            if let percent = progress?.percent {
                "Loading stopped at \(percent)%. It will go on from here."
            } else {
                "Loading stopped. It will go on from here."
            }
        case .gap: "Almost everything is here"
        case nil: nil
        }
    }

    private var head: some View {
        VStack(spacing: Spacing.regular) {
            Image(systemName: symbol)
                .font(.system(size: PhoneMetrics.outcomeSymbol))
                .foregroundStyle(hasStopped ? PhoneTone.waitingForYou.color : PhoneTone.green.color)
                .accessibilityHidden(true)
            Text(title)
                .font(TypeScale.screenTitle)
                .multilineTextAlignment(.center)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityAddTraits(.isHeader)
            if let detail {
                Text(detail)
                    .font(.subheadline)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private var symbol: String {
        switch progress?.phase {
        case .stopped(offline: true): "wifi.slash"
        case .stopped(offline: false): "exclamationmark.triangle"
        case .loading, .slow, .gap, nil: "checkmark.circle.fill"
        }
    }

    // MARK: - The bar

    /// The percent with the count under it; with no count a moving bar, and none once the loading stopped.
    @ViewBuilder
    private func bar(_ progress: FirstLoadProgress) -> some View {
        if progress.phase != .gap {
            if let total = progress.total, let percent = progress.percent {
                VStack(spacing: Spacing.regular) {
                    ThinProgressBar(value: Double(percent) / 100, tone: .accent)
                        .accessibilityElement(children: .ignore)
                        .accessibilityLabel("Progress")
                        .accessibilityValue("\(percent)%")
                    HStack {
                        Text("\(number(progress.received)) of \(number(total))")
                        Spacer()
                        Text("\(percent)%")
                    }
                    .font(TypeScale.meta)
                    .monospacedDigit()
                    .foregroundStyle(.secondary)
                }
            } else if !hasStopped {
                MovingBar()
                    .accessibilityElement(children: .ignore)
                    .accessibilityLabel("Progress")
                    .accessibilityValue("Loading")
            }
        }
    }

    private func number(_ value: Int) -> String {
        value.formatted(.number.locale(locale))
    }

    // MARK: - The bottom

    private var towerAtStart: String { TowerText.sentenceName(macName) }

    @ViewBuilder
    private func foot(_ progress: FirstLoadProgress) -> some View {
        switch progress.phase {
        case .loading:
            footLine("Keep Watchtower open. This happens only once.").foregroundStyle(.secondary)
        case .slow:
            footLine("Taking longer than usual. Check that \(TowerText.name(macName)) is awake.")
                .foregroundStyle(PhoneTone.waitingForYou.color)
        case .stopped:
            EmptyView()
        case .gap:
            footLine("\(gapText(progress)) \(towerAtStart) will keep trying.").foregroundStyle(PhoneTone.waitingForYou.color)
        }
    }

    private func footLine(_ text: String) -> some View {
        Text(text)
            .font(TypeScale.meta)
            .multilineTextAlignment(.center)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func gapText(_ progress: FirstLoadProgress) -> String {
        let missing = progress.rows.filter { $0.state == .missing }.map(\.section.title)
        return missing.isEmpty ? "Some data is not loaded yet." : "\(missing.joined(separator: ", ")): not loaded yet."
    }

    @ViewBuilder
    private func actions(_ progress: FirstLoadProgress) -> some View {
        switch progress.phase {
        case .loading, .slow:
            openNowButton
        case .stopped:
            Button("Try again", action: retry).buttonStyle(ProminentActionStyle())
            openNowButton
        case .gap:
            Button("Open Inbox", action: openInbox).buttonStyle(ProminentActionStyle())
        }
    }

    private var openNowButton: some View {
        Button("Open now", action: openNow).buttonStyle(SecondaryActionStyle())
    }
}

/// How a row is drawn: of the sections still loading only the first spins, and none once the loading stopped.
enum FirstLoadRowMark {
    case current, waiting, done, empty, missing

    init(_ row: FirstLoadRow, in progress: FirstLoadProgress) {
        switch row.state {
        case .done: self = .done
        case .empty: self = .empty
        case .missing: self = .missing
        case .loading:
            let isFirst = progress.rows.first { $0.state == .loading }?.section == row.section
            if case .stopped = progress.phase {
                self = .waiting
            } else {
                self = isFirst ? .current : .waiting
            }
        }
    }

    /// nil: the spinner.
    var symbol: String? {
        switch self {
        case .current: nil
        case .waiting: "circle"
        case .done: "checkmark.circle.fill"
        case .empty: "minus.circle"
        case .missing: "exclamationmark.circle"
        }
    }

    var color: Color {
        switch self {
        case .current, .waiting, .empty: .secondary
        case .done: PhoneTone.green.color
        case .missing: PhoneTone.waitingForYou.color
        }
    }

    var spoken: String {
        switch self {
        case .current: "loading"
        case .waiting: "waiting"
        case .done: "loaded"
        case .empty: "nothing here yet"
        case .missing: "not loaded yet"
        }
    }
}

private struct FirstLoadRowView: View {
    let row: FirstLoadRow
    let mark: FirstLoadRowMark

    var body: some View {
        HStack(spacing: Spacing.medium) {
            FirstLoadMarkIcon(mark: mark).frame(width: PhoneMetrics.stepColumn)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(row.section.title)
                    .font(.body)
                    .foregroundStyle(mark == .waiting ? Color.secondary : Color.primary)
                if mark == .empty {
                    Text("Nothing here yet").font(TypeScale.meta).foregroundStyle(.secondary)
                }
            }
            .fixedSize(horizontal: false, vertical: true)
        }
        .frame(minHeight: PhoneMetrics.minTouch, alignment: .leading)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(row.section.title), \(mark.spoken)")
    }
}

/// A row's mark. Its column has a fixed width, so it stops growing before the accessibility text sizes.
struct FirstLoadMarkIcon: View {
    let mark: FirstLoadRowMark

    var body: some View {
        Group {
            if let symbol = mark.symbol {
                Image(systemName: symbol).foregroundStyle(mark.color)
            } else {
                ProgressView()
            }
        }
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
    }
}

/// A bar with no known end: a third of it goes from side to side. Under Reduce Motion it stands in the middle.
struct MovingBar: View {
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var atEnd = false

    private static let share: CGFloat = 0.34

    var body: some View {
        GeometryReader { proxy in
            let room = proxy.size.width * (1 - Self.share)
            ZStack(alignment: .leading) {
                Capsule().fill(Fill.card)
                Capsule()
                    .fill(PhoneTone.accent.color)
                    .frame(width: proxy.size.width * Self.share)
                    .offset(x: reduceMotion ? room / 2 : atEnd ? room : 0)
                    .animation(reduceMotion ? nil : .easeInOut(duration: 1.6).repeatForever(autoreverses: true), value: atEnd)
            }
        }
        .frame(height: PhoneMetrics.progressBar)
        .onAppear { atEnd = true }
    }
}
