import os
import SwiftUI
import WatchtowerCore

/// The welcome tour over the main screen (spec 2026-12-10 "The screen"): a
/// native toolbar — the title, the mode picker, **Don't show again** and
/// **Start using Watchtower** — over the map page (`WelcomeTourWebView`),
/// or over a native fallback when the page cannot show (its data does not
/// load or it reports an error) or is not ready within 3 s — then the page
/// goes on loading under the fallback and replaces it once ready. The toolbar
/// works whatever the page does. The tour takes the keyboard while it is up
/// (`WelcomeTourKeyboard`): the page once ready, the screen itself before
/// and in the fallback. Esc closes for this launch: natively, and through
/// the page's `close` message when the page has the keyboard.
struct WelcomeTourScreen: View {
    @Environment(AppState.self) private var appState
    @State private var model: WelcomeTourModel
    @State private var keyboard = WelcomeTourKeyboard()
    /// The page's data, read once on appear; nil until then or when it
    /// cannot be read (the fallback shows).
    @State private var page: Page?

    struct Page {
        let modules: [WelcomeTourModule]
        let injected: WelcomeTourInjected
    }

    /// `model` is the screen's state; the design shots pass one already
    /// ready or failed.
    @MainActor init(model: WelcomeTourModel? = nil) {
        _model = State(initialValue: model ?? WelcomeTourModel())
    }

    var body: some View {
        VStack(spacing: 0) {
            WelcomeTourToolbar(
                mode: $model.mode,
                modeEnabled: !model.showsFallback,
                onDontShowAgain: { appState.closeWelcomeTour(dontShowAgain: true) },
                onStart: { appState.closeWelcomeTour(dontShowAgain: false) }
            )
            Divider()
            content
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
        .background(Surface.window.ignoresSafeArea())
        .background(WelcomeTourKeyboardHolder(keyboard: keyboard, holds: model.phase != .ready) { model.requestClose() })
        .onExitCommand { model.requestClose() }
        .onChange(of: model.closeRequested) { _, requested in
            if requested { appState.closeWelcomeTour(dontShowAgain: false) }
        }
        .onAppear(perform: load)
    }

    /// The page stays mounted, hidden, under the fallback of a page that
    /// missed its deadline (`.slow`), so a late `ready` still shows the map;
    /// only a failure takes it down.
    private var content: some View {
        ZStack {
            if model.phase != .failed, let page {
                WelcomeTourWebView(
                    data: page.injected, mode: model.mode, keyboard: keyboard, interactive: model.phase == .ready
                ) { message in
                    guard let module = model.handle(message) else { return }
                    appState.openTourModule(module, in: page.modules)
                }
                // The page draws its dark map once ready; until then nothing
                // white flashes in, and no click reaches it.
                .opacity(model.phase == .ready ? 1 : 0)
                .allowsHitTesting(model.phase == .ready)
                .overlay {
                    if model.phase == .loading { ProgressView().controlSize(.small) }
                }
            }
            if model.showsFallback {
                WelcomeTourFallback { appState.closeWelcomeTour(dontShowAgain: false) }
                    .background(Surface.window)
            }
        }
    }

    /// Reads the tour's data and arms the ready deadline; data that does
    /// not load shows the fallback at once.
    private func load() {
        guard page == nil else { return }
        do {
            guard let folder = AppBundle.resources.url(forResource: "WelcomeTourWeb", withExtension: nil) else {
                throw WelcomeTourData.LoadError.unreadable(file: "WelcomeTourWeb", reason: "not in the app")
            }
            let bundle = try WelcomeTourData.load(from: folder.appendingPathComponent("data"))
            page = Page(
                modules: bundle.modules,
                injected: WelcomeTourInjected(bundle: bundle, hidden: appState.welcomeTourHiddenModules(bundle.modules))
            )
            model.start()
        } catch {
            welcomeTourScreenLog.error("Welcome tour data did not load: \(String(describing: error), privacy: .public)")
            model.handle(.error(String(describing: error)))
        }
    }
}

private let welcomeTourScreenLog = Logger(subsystem: Constants.bundleID, category: "welcome-tour")

/// The tour's native toolbar.
struct WelcomeTourToolbar: View {
    @Binding var mode: WelcomeTourMode
    /// Off over the fallback: there is no map to switch.
    var modeEnabled = true
    let onDontShowAgain: () -> Void
    let onStart: () -> Void

    var body: some View {
        KitPaneHeader {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text("Welcome to Watchtower")
                    .font(.headline)
                Text("An IAE: communication, knowledge and work in one environment")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            .lineLimit(1)
        } center: {
            Spacer(minLength: 0)
            KitSegmentedPicker(
                title: "Tour mode",
                selection: $mode,
                segments: [
                    KitSegment(value: .explore, title: "Explore"),
                    KitSegment(value: .whereItRuns, title: "Where it runs"),
                    KitSegment(value: .flows, title: "See it work together")
                ]
            )
            .fixedSize()
            .disabled(!modeEnabled)
            Spacer(minLength: 0)
        } trailing: {
            Button("Don't show again", action: onDontShowAgain)
                .buttonStyle(.kitSecondary)
            Button("Start using Watchtower", action: onStart)
                .buttonStyle(.kitPrimary)
                // The way out must not hide in the corner: a full-size
                // button in the small-control header.
                .controlSize(.large)
                // Esc closes wherever the focus is outside the page.
                .keyboardShortcut(.cancelAction)
        }
        .controlSize(.small)
    }
}

/// What shows when the map cannot: the tour's three beats, one line each,
/// and the way out.
struct WelcomeTourFallback: View {
    let onStart: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.large) {
            Text("The interactive map could not load. In short:")
                .font(.callout)
                .foregroundStyle(.secondary)
            VStack(alignment: .leading, spacing: Spacing.medium) {
                beat("What is inside", "Communication, knowledge and work, as modules around one shared core.")
                beat("Where it runs", "On your computer: the app you work in and the tower in the background.")
                beat("How it works together", "What one module learns, the next one uses: a message becomes a task.")
            }
            // The toolbar's Start is the screen's one primary action.
            Button("Start using Watchtower", action: onStart)
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
        .frame(maxWidth: ReadableColumn.maxLineWidth, alignment: .leading)
        .padding(Spacing.hero)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    private func beat(_ title: String, _ line: String) -> some View {
        (Text(title + ". ").fontWeight(.semibold) + Text(line).foregroundStyle(.secondary))
            .font(.body)
    }
}
