import os
import SwiftUI
import UIKit
import UserNotifications
import WatchtowerSync

/// The silent-push wake path: CKSyncEngine owns subscriptions and push
/// registration (and fetches on a push by itself); the app turns a
/// `content-available` push into a light fetch that rides the engine's.
final class AppDelegate: NSObject, UIApplicationDelegate, UNUserNotificationCenterDelegate {
    /// Set once the root exists. Static because a background push launch
    /// reaches the delegate before any view appears; weak because the
    /// app's boot state owns the root. Read through the root, since the link
    /// flow replaces its environment.
    @MainActor static weak var root: AppRoot? {
        didSet {
            openPendingTap()
            deliverPendingPushToken()
        }
    }

    /// A tap that launched the app arrives before the root exists; it opens once the root does.
    @MainActor private static var pendingTap: AlertDestination?

    @MainActor private static func openPendingTap() {
        guard let root, let tap = pendingTap else { return }
        pendingTap = nil
        root.open(tap)
    }

    /// An APNs token arriving before the root exists; it goes on once the root does.
    @MainActor private static var pendingPushToken: Data?

    /// The relay's copy of the token (`RelayPushRegistrar`): nothing while the relay is off.
    @MainActor static func pushTokenArrived(_ token: Data) {
        guard let root else {
            pendingPushToken = token
            return
        }
        root.relayPush?.tokenArrived(token)
    }

    @MainActor private static func deliverPendingPushToken() {
        guard root != nil, let token = pendingPushToken else { return }
        pendingPushToken = nil
        pushTokenArrived(token)
    }

    /// Which sessions a silent push is for: a payload with `ck` is CloudKit's, anything else the relay's.
    static func pushScope(_ userInfo: [AnyHashable: Any]) -> PushOrigin? {
        PushRouting.origin(ofRemoteNotification: userInfo, cloudKit: TransportFactory.cloudKit.wake)
    }

    private static let logger = Logger(subsystem: "WatchtowerMobile", category: "AppDelegate")

    /// Keeps MetricKit's reports for Settings → Battery; held for the
    /// process's lifetime.
    private var metricSubscriber: MetricSubscriber?

    /// Whether this process counts its cold launch: not while it only
    /// hosts XCTest.
    private var countsLaunch = false
    private var coldLaunch = ColdLaunchClassifier()

    /// Starts classifying the cold launch (`ColdLaunchClassifier`) and
    /// subscribes to MetricKit. Nothing while the app only hosts XCTest.
    func application(
        _ application: UIApplication,
        didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]? = nil
    ) -> Bool {
        let environment = ProcessInfo.processInfo.environment
        guard !WatchtowerMobileApp.Boot.isHostingTests(environment) else { return true }
        countsLaunch = true
        UNUserNotificationCenter.current().delegate = self
        let diagnostics = BatteryDiagnostics.shared
        recordColdLaunch(coldLaunch.launched(
            forRemoteNotification: launchOptions?[.remoteNotification] != nil,
            prewarmed: ColdLaunchClassifier.isPrewarmed(environment)
        ))
        let subscriber = MetricSubscriber(history: diagnostics.metrics)
        subscriber.register()
        metricSubscriber = subscriber
        // A launch that reads `.background` here (a silent push, a prewarm —
        // and, in a scene-based app, a tap too) starts the replica
        // observations suspended; the scene's first non-background phase
        // resumes them (`WatchtowerMobileApp`). Never while hosting XCTest
        // (the guard above): the tests drive their own gates.
        if application.applicationState == .background {
            MainActor.assumeIsolated { ReplicaObservationGate.shared.setSuspended(true) }
        }
        return true
    }

    // The completion-handler forms, not the async ones: an async delegate method's @objc thunk calls UIKit's
    // completion from the cooperative pool, and UIKit asserts it runs on the main thread (a tap aborted the app).
    // Each completion goes through `MainThread.run`, after the work it waits for.

    /// A work alert arriving in the foreground: a banner and sound, unless its screen is already on top.
    nonisolated func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        willPresent notification: UNNotification,
        withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void
    ) {
        let destination = AlertDestination.destination(userInfo: notification.request.content.userInfo)
        MainThread.run {
            completionHandler(
                AlertDestination.foregroundOptions(for: destination, onScreen: Self.root?.env.navigation.alertOnScreen))
        }
    }

    /// A tap on a work alert opens its screen.
    nonisolated func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        didReceive response: UNNotificationResponse,
        withCompletionHandler completionHandler: @escaping () -> Void
    ) {
        let destination = AlertDestination.tapped(
            actionIdentifier: response.actionIdentifier, userInfo: response.notification.request.content.userInfo)
        Self.receiveTap(destination, open: { Self.openTap($0) }, completion: completionHandler)
    }

    /// A tap's screen opens (`open`), then `completion` runs, both on the main thread, from whatever thread
    /// the tap arrives on.
    nonisolated static func receiveTap(
        _ destination: AlertDestination?,
        open: @escaping @MainActor (AlertDestination) -> Void,
        completion: @escaping () -> Void
    ) {
        MainThread.run {
            if let destination {
                open(destination)
            }
            completion()
        }
    }

    /// Opens now, or once the root exists.
    @MainActor private static func openTap(_ destination: AlertDestination) {
        pendingTap = destination
        openPendingTap()
    }

    /// The scene became active: the first activation of a process not yet
    /// classified is a foreground cold launch.
    func sceneBecameActive() {
        recordColdLaunch(coldLaunch.becameActive())
    }

    private func recordColdLaunch(_ event: EnergyEvent?) {
        guard countsLaunch, let event else { return }
        BatteryDiagnostics.shared.counter.record(event)
    }

    func application(_ application: UIApplication, didRegisterForRemoteNotificationsWithDeviceToken deviceToken: Data) {
        Task { @MainActor in Self.pushTokenArrived(deviceToken) }
    }

    func application(_ application: UIApplication, didFailToRegisterForRemoteNotificationsWithError error: any Error) {
        RelayPushRegistrar.logRegistrationFailure(error)
    }

    func application(
        _ application: UIApplication,
        didReceiveRemoteNotification userInfo: [AnyHashable: Any],
        fetchCompletionHandler completionHandler: @escaping (UIBackgroundFetchResult) -> Void
    ) {
        BatteryDiagnostics.shared.counter.record(.silentPush)
        recordColdLaunch(coldLaunch.receivedPush())
        // Fetched at once by every session of the push's database; pushes
        // landing during a fetch share one follow-up per session
        // (`HubSession.handlePush`), and each push gets its completion
        // when the fetch serving it ends or at iOS's deadline, whichever
        // comes first (`PushCompletion`). In the foreground a fallback fetch
        // also polls the zones. The arrival is stamped here, before any
        // hop, so the CloudKit run that covers it is one begun after it.
        let arrivedAt = Date()
        let inForeground = application.applicationState == .active
        // Read before the hop: the payload is not Sendable.
        let scope = Self.pushScope(userInfo)
        Task { @MainActor in
            guard let env = Self.root?.env else {
                Self.logger.warning("remote notification with no environment (degraded boot?)")
                completionHandler(.noData)
                return
            }
            PushCompletion.serve(
                env, arrivedAt: arrivedAt, inForeground: inForeground, scope: scope, startWork: BackgroundWork.starter()
            ) {
                completionHandler($0.backgroundFetchResult)
            }
        }
    }
}

/// A silent push's completion within iOS's budget (~30 s of background
/// time): the fetch serving the push races `deadline`, and whichever ends
/// first completes, exactly once. A fetch past the deadline keeps going —
/// inside the push's background task (`BackgroundWork`), so iOS does not suspend
/// the app mid-transaction — and only its report is dropped.
@MainActor
enum PushCompletion {
    /// Under iOS's ~30 s, with room for the completion itself.
    nonisolated static let deadline: Duration = .seconds(25)

    /// `outcomeAtDeadline` is what the deadline reports. `sleep` is the
    /// deadline's wait (tests step it).
    static func race(
        deadline: Duration = Self.deadline,
        sleep: @escaping @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) },
        fetch: @escaping @MainActor () async -> FetchOutcome,
        outcomeAtDeadline: @escaping @MainActor () -> FetchOutcome,
        completion: @escaping @MainActor (FetchOutcome) -> Void
    ) {
        let once = Once()
        let timer = Task { @MainActor in
            do {
                try await sleep(deadline)
            } catch {
                return
            }
            if once.claim() {
                completion(outcomeAtDeadline())
            }
        }
        Task { @MainActor in
            let outcome = await fetch()
            timer.cancel()
            if once.claim() {
                completion(outcome)
            }
        }
    }

    /// One silent push on `env`, for the sessions of `scope`'s database
    /// (nil: every session): a background task keeps the app running
    /// until the fetch returns, past a completion sent at the deadline, and
    /// the replica is held usable meanwhile (`BackgroundWork`). A push that
    /// launched the app may be served before the boot's own writes ran: the
    /// work lasts until the boot ends too, without holding back the
    /// completion. The deadline reports `.noData`: the push's own fetch has
    /// not ended then, so nothing says it failed.
    static func serve(
        _ env: AppEnvironment,
        arrivedAt: Date,
        inForeground: Bool,
        scope: PushOrigin? = nil,
        startWork: BackgroundWork.Starter,
        sleep: @escaping @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) },
        completion: @escaping @MainActor (FetchOutcome) -> Void
    ) {
        let endWork = startWork("silent-push-fetch")
        race(
            sleep: sleep,
            fetch: {
                let outcome = await env.handlePush(at: arrivedAt, inForeground: inForeground, scope: scope)
                Task { @MainActor in
                    await env.waitForBoot()
                    endWork()
                }
                return outcome
            },
            outcomeAtDeadline: { .noData },
            completion: completion
        )
    }

    /// The once-flag: the first `claim()` wins.
    @MainActor
    private final class Once {
        private var claimed = false

        func claim() -> Bool {
            defer { claimed = true }
            return !claimed
        }
    }
}

extension FetchOutcome {
    /// What a silent push's completion reports to iOS.
    var backgroundFetchResult: UIBackgroundFetchResult {
        switch self {
        case .newData: .newData
        case .noData: .noData
        case .failed: .failed
        }
    }
}

@main
struct WatchtowerMobileApp: App {
    @UIApplicationDelegateAdaptor(AppDelegate.self) private var appDelegate

    /// The live environment, or why the replica could not open. Every tab
    /// needs the store, so an open failure is a readable full-screen state,
    /// never a crash. While the app only hosts XCTest it boots nothing: no
    /// replica, demo seed, recorder recovery, fetch loop or push
    /// registration runs beside the environments the tests build.
    enum Boot {
        case ready(AppRoot)
        case failed(String)
        /// The Keychain is locked (a push launched the app before the first
        /// unlock since a restart): the device id cannot be read
        /// (`KeyStoreError.locked`), and a new identity would unlink the
        /// phone from its Mac. The boot runs again once protected data is
        /// available.
        case waitingForUnlock
        case hostingTests

        /// The app only hosts XCTest: the scene drives no gates.
        var isTestHost: Bool {
            if case .hostingTests = self { return true }
            return false
        }

        /// XCTest sets `XCTestConfigurationFilePath` in the process it
        /// injects the test bundle into; a normal launch never has it.
        nonisolated static func isHostingTests(_ environment: [String: String]) -> Bool {
            environment["XCTestConfigurationFilePath"] != nil
        }

        @MainActor
        /// `makeRoot` is for tests: the app builds its own.
        static func make(
            processEnvironment: [String: String] = ProcessInfo.processInfo.environment,
            makeRoot: @MainActor () throws -> AppRoot = { try AppRoot.live() }
        ) -> Self {
            if isHostingTests(processEnvironment) {
                return .hostingTests
            }
            do {
                let root = try makeRoot()
                AppDelegate.root = root
                // Only the live transport has an engine for a push to wake;
                // the demo path registers for nothing.
                if root.env.backend == .live {
                    UIApplication.shared.registerForRemoteNotifications()
                }
                return .ready(root)
            } catch KeyStoreError.locked {
                Logger(subsystem: "WatchtowerMobile", category: "Boot")
                    .notice("keychain locked before the first unlock: the boot waits for it")
                return .waitingForUnlock
            } catch let keychain as KeyStoreError {
                Logger(subsystem: "WatchtowerMobile", category: "Boot")
                    .critical("boot failed: keychain \(String(describing: keychain), privacy: .public)")
                return .failed("The Keychain could not read this iPhone's Watchtower keys (\(keychain)).")
            } catch {
                Logger(subsystem: "WatchtowerMobile", category: "Boot")
                    .critical("boot failed: \(error.localizedDescription, privacy: .public)")
                return .failed(error.localizedDescription)
            }
        }
    }

    @State private var boot: Boot
    /// The demo tour over a live root (#174): Welcome's Try the Demo starts
    /// it, Exit Demo ends it.
    @State private var demoTour = DemoTour()
    @Environment(\.scenePhase) private var scenePhase

    /// The connector-call names go in first: the boot below may already
    /// decode inbox or chat records (`ConnectorToolNamesBootstrap`).
    init() {
        ConnectorToolNamesBootstrap.run()
        _boot = State(initialValue: Boot.make())
    }

    var body: some Scene {
        WindowGroup {
            Group {
                switch boot {
                case let .ready(root):
                    ReadyRootView(root: root, demoTour: demoTour)
                case let .failed(message):
                    BootFailureView(message: message)
                case .waitingForUnlock:
                    WaitingForUnlockView {
                        boot = Boot.make()
                        // Built while active: no phase change will tell it.
                        if scenePhase == .active { becameActive() }
                    }
                case .hostingTests:
                    Color.clear
                }
            }
            // The first activation classifies a cold launch not yet
            // classified as a foreground one (`ColdLaunchClassifier`). The
            // replica observations rest while the app is in the background
            // and each delivers its latest value on the return; not while
            // the app only hosts XCTest (the tests drive their own gates).
            // A boot waiting for the unlock follows the phase too, so the
            // root it builds later finds the gates already open. Each
            // activation sends the kept unlink farewells again
            // (`AppRoot.becameActive`); a background launch never does.
            // The first activation also marks the launch the user saw
            // (`AppProcess.launchAge`, board #3119) here, at the app's own
            // scene: the root tabs that also mark it are not mounted during
            // onboarding or before a Mac is linked.
            .onChange(of: scenePhase, initial: true) {
                if scenePhase == .active {
                    AppProcess.noteActivated()
                    appDelegate.sceneBecameActive()
                    becameActive()
                }
                if !boot.isTestHost {
                    // The replica's file locks rest too (0xdead10cc). On the
                    // return the database resumes first, so the observations
                    // the gate then delivers read a usable replica.
                    DatabaseSuspension.shared.setBackground(scenePhase == .background)
                    ReplicaObservationGate.shared.setSuspended(scenePhase == .background)
                }
            }
        }
    }
}

extension WatchtowerMobileApp {
    /// The app is active over a built root: its activation work runs.
    @MainActor
    private func becameActive() {
        if case let .ready(root) = boot {
            root.becameActive()
        }
    }
}

/// Full-screen state for a boot that failed (the Keychain, the hub registry,
/// the app group). A hub whose replica cannot open is unopened instead
/// (`UnopenedMacsView`).
struct BootFailureView: View {
    let message: String

    var body: some View {
        ContentUnavailableView {
            Label("Watchtower can't start", systemImage: "externaldrive.badge.xmark")
        } description: {
            Text("The on-device database could not be opened.\n\(message)")
        }
    }
}

/// The boot while the Keychain is locked (`Boot.waitingForUnlock`): asks
/// for the unlock and retries the boot until it gets past the lock. It
/// retries on `protectedDataDidBecomeAvailable`, and every
/// `retryInterval` while protected data is available: a background launch
/// may draw nothing until the owner opens the app, by when the
/// notification has passed, and a retry that is still locked out leaves
/// this view up, so the loop tries again.
struct WaitingForUnlockView: View {
    static let retryInterval: Duration = .seconds(2)
    let retry: @MainActor () -> Void

    var body: some View {
        ContentUnavailableView {
            Label("Unlock your iPhone to continue", systemImage: "lock")
        } description: {
            Text("Watchtower starts once this iPhone is unlocked.")
        }
        .task {
            while !Task.isCancelled {
                if UIApplication.shared.isProtectedDataAvailable {
                    retry()
                }
                try? await Task.sleep(for: Self.retryInterval)
            }
        }
        .onReceive(NotificationCenter.default.publisher(for: UIApplication.protectedDataDidBecomeAvailableNotification)) { _ in
            retry()
        }
    }
}

/// A built root, or the demo tour over it (#174): Welcome's Try the Demo
/// is offered over a live root only (the unsigned build is the demo
/// already), and a tour that cannot start says so.
struct ReadyRootView: View {
    let root: AppRoot
    let demoTour: DemoTour

    var body: some View {
        if let tour = demoTour.root {
            DemoTourFrame(exit: { demoTour.exit() }, content: { AppRootView(root: tour) })
                // The tour's view settings (the Inbox's folds) live in its own suite, cleared with it.
                .defaultAppStorage(UserDefaults(suiteName: AppRoot.tourDefaultsSuite) ?? .standard)
        } else {
            AppRootView(root: root)
                .environment(\.startDemoTour, startTour)
                .alert("Demo unavailable", isPresented: failureShown) {
                    Button("OK", role: .cancel) {}
                } message: {
                    Text(demoTour.failure ?? "")
                }
        }
    }

    private var failureShown: Binding<Bool> {
        Binding(
            get: { demoTour.failure != nil },
            set: { shown in
                if !shown { demoTour.dismissFailure() }
            }
        )
    }

    private var startTour: (@MainActor () -> Void)? {
        guard !root.isDemo else { return nil }
        return { [root, demoTour] in
            Task { await demoTour.start(over: root) }
        }
    }
}

/// The demo tour's banner stacked above its tabs (#3353). A `safeAreaInset` would not do: a pushed screen's navigation
/// bar ignores an inset laid over the `TabView`, so it drew over the banner and the banner took the back button's taps.
struct DemoTourFrame<Content: View>: View {
    let exit: () -> Void
    @ViewBuilder let content: Content

    var body: some View {
        VStack(spacing: 0) {
            DemoTourBanner(exit: exit)
            content
        }
    }
}

/// The demo tour's bar above the tabs: what is on screen, and the way out.
struct DemoTourBanner: View {
    let exit: () -> Void

    var body: some View {
        HStack(spacing: Spacing.medium) {
            Image(systemName: "play.rectangle")
                .foregroundStyle(.secondary)
                .accessibilityHidden(true)
            Text("Demo: sample towers and data")
                .font(.subheadline)
                .frame(maxWidth: .infinity, alignment: .leading)
            Button("Exit Demo", action: exit)
                .buttonStyle(BannerButtonStyle())
        }
        .padding(.horizontal, Spacing.large)
        .padding(.vertical, Spacing.small)
        .background(Fill.card)
        .overlay(alignment: .bottom) { CardRowDivider() }
    }
}

extension EnvironmentValues {
    /// Welcome's Try the Demo (#174): set by the app over a live root; nil
    /// (the unsigned build, which is the demo already) hides the button.
    @Entry var startDemoTour: (@MainActor () -> Void)?
}
