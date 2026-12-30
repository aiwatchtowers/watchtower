import SwiftUI
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// "What matters to you" in Tune, against screen 10 of
/// `docs/design/mockups/quiet-start` and E and G of `inbox-setup-mac`.
@MainActor
enum InboxTuneSetupShotFixtures {
    private typealias Sample = InboxSetupSample

    private static var paths: [String] = []
    private static let defaultsSuite = "InboxTuneSetupShotFixtures"
    /// The least width of the pane Tune stands in.
    private static let narrow = PaneWidth.detailMin

    static func cleanUp() {
        paths.forEach(TestDatabase.cleanup(path:))
        paths = []
        UserDefaults().removePersistentDomain(forName: defaultsSuite)
    }

    static var shots: [DesignShot] {
        let tab = NSSize(width: 1010, height: 620)
        return [
            shot("row", tab) { try await inbox(try await rules(), isOpen: false) },
            shot("no-chat", tab) { try await inbox(try await rules(), isOpen: false, opensChat: false) },
            shot("row-states", NSSize(width: 620, height: 0)) { try await rows(width: 620) },
            shot("row-states-narrow", NSSize(width: narrow, height: 0)) { try await rows(width: narrow) },
            shot("check", tab) { try await inbox(try await newDraft(), isOpen: true) },
            shot("words", tab) {
                let sample = try await newDraft()
                sample.model.editWords()
                return try await inbox(sample, isOpen: true)
            },
            shot("check-narrow", NSSize(width: narrow, height: 620)) { pane(try await newDraft()) },
            shot("guesses-narrow", NSSize(width: narrow, height: 620)) {
                let sample = try await Sample.on(.words)
                sample.model.setMark(true, for: Sample.guesses[0])
                return pane(sample)
            },
            shot("drafting-narrow", NSSize(width: narrow, height: 620)) { pane(try await Sample.on(.drafting)) }
        ]
    }

    private static func shot(
        _ name: String, _ size: NSSize, _ prepare: @escaping @MainActor () async throws -> AnyView
    ) -> DesignShot {
        DesignShot(name: "inbox-tune-setup-\(name)", prepare: prepare, size: size)
    }

    /// Two on top, one folded.
    private static func rules() async throws -> Sample {
        let sample = Sample(state: "rules", rules: [
            Sample.colleague.saved("k1"), Sample.tickets.saved("k2"), Sample.release.saved("k3")
        ])
        await sample.model.load()
        return sample
    }

    /// A new draft beside a rule kept from Important (E).
    private static func newDraft() async throws -> Sample {
        let kept = Sample.rule("Messages to you from Colleague B", key: "k9", origin: "guess", senders: ["1:U2"])
        let sample = Sample(state: "rules", rules: [Sample.tickets.saved("k2"), kept])
        sample.tower.setup.guesses = []
        await sample.model.load()
        sample.model.editWords()
        sample.model.words = "Anything from Colleague A. Tickets assigned to me."
        sample.draft.answer = .success(.init(rules: [
            Sample.colleague, Sample.rule("Reactions in #release", action: "fold", channels: ["1:C1"])
        ], wishes: []))
        sample.model.setUp()
        _ = await settles { sample.model.screen == .check }
        return sample
    }

    /// Each state of the row (G), and the one of screen 10.
    private static func rows(width: CGFloat) async throws -> AnyView {
        let unread = Sample(state: "rules")
        unread.tower.getError = TowerWriteError(Sample.down)
        let samples = [try await rules(), Sample(state: "rules"), Sample(), unread]
        for sample in samples { await sample.model.load() }
        let loading = Sample()
        loading.model.stop() // it reads nothing, so it stays loading
        let models = samples.map(\.model) + [loading.model]
        return AnyView(VStack(spacing: Spacing.medium) {
            ForEach(Array(models.enumerated()), id: \.offset) { _, model in
                InboxTuneSetupRow(model: model) {}
            }
        }
        .padding(.vertical, Spacing.medium)
        .frame(width: width)
        .detailBackground())
    }

    private static func pane(_ sample: Sample) -> AnyView {
        AnyView(InboxTuneSetupPane(model: sample.model, onBack: {}, onClose: {}, onSaved: {})
            .frame(width: narrow)
            .environment(AppState())
            .detailBackground())
    }

    /// The Inbox tab with Tune open; `opensChat` false: its chat could not be made.
    private static func inbox(_ sample: Sample, isOpen: Bool, opensChat: Bool = true) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let defaults = UserDefaults(suiteName: defaultsSuite) ?? .standard
        defaults.removePersistentDomain(forName: defaultsSuite)
        var feed = try InboxListShotFixtures.feed()
        feed.setup = FeedSetup(state: "rules", freshStart: "none", freshStartAt: 0, freshStartError: "", waiting: 0)
        // Labeled: the init's last closure is findCLI, not the clock.
        // swiftlint:disable:next trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: defaults, clock: { InboxListFeeds.now })
        await vm.followWriting(try FeedCaseTransport.serving(feed, pool: pool))
        let chat = try await InboxTuneShotFixtures.chat(pool)
        var inbox = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in }, makeTuneChat: { _ in opensChat ? chat : nil }, tuneOpen: true,
            tuneSetupOpen: isOpen)
        inbox.now = InboxListFeeds.now
        inbox.setup = sample.model
        return AnyView(inbox.environment(AppState()).detailBackground())
    }
}
