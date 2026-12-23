import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// Screen-local state of the "New Voice Idea" window: a plain text the user
/// types or speaks to macOS dictation, saved as one idea. It lives and dies
/// with the window (docs/superpowers/specs/2026-12-22-macos-dictation-design.md, S3).
@MainActor
@Observable
final class QuickCaptureViewModel {
    enum State: Equatable { case editing, saving, saved }

    var text = ""
    private(set) var state = State.editing
    private(set) var error: String?
    /// 0: queued for the always-on hub, which gives the idea its id.
    private(set) var savedIdeaID: Int?

    @ObservationIgnored private let preference: () -> Int?
    @ObservationIgnored private let startDictation: () -> Bool
    /// This opening has not tried to start dictation yet.
    @ObservationIgnored private var startPending = false
    /// Tells a save that outlived its window from the opening on screen.
    @ObservationIgnored private var opening = 0

    init(preference: @escaping () -> Int?, startDictation: @escaping () -> Bool) {
        self.preference = preference
        self.startDictation = startDictation
    }

    /// The window scene is reused, so nothing of the last opening may stay.
    func opened() {
        opening += 1
        text = ""
        state = .editing
        error = nil
        savedIdeaID = nil
        startPending = true
    }

    /// The editor has the keyboard: starts dictation, once per opening and
    /// only when it is known to be on. Otherwise macOS could open its own
    /// window over a user who only wants to type.
    func editorIsTarget() {
        guard startPending else { return }
        startPending = false
        if preference() == 1 { _ = startDictation() }
    }

    func closed() {
        opening += 1
        startPending = false
        text = ""
    }

    /// People press Esc to end macOS dictation; it must not drop their text.
    var closesOnEscape: Bool { state == .editing && Self.title(of: text) == nil }

    /// Go writes the idea (`ideas.create`); a second Save while one is
    /// pending is ignored. The press's key is the idea's text: Save again
    /// after a failure with no answer re-sends the same request_id, so a
    /// first send that landed is not saved twice. `endEditing` ends dictation
    /// and commits text still being composed, which is read a turn later.
    func save(tower: (any TowerSending)?, endEditing: () -> Void, nextTurn: () async -> Void) async {
        guard state == .editing else { return }
        state = .saving
        error = nil
        let opening = opening
        endEditing()
        let committed = text
        await nextTurn()
        // Closed in that one turn: the text is gone, but Save was pressed first.
        let essence = opening == self.opening ? text : committed
        guard let title = Self.title(of: essence) else { return finish(opening, error: "Nothing to save.") }
        do {
            guard let tower else { throw TowerWriteError(TowerText.daemonDown) }
            let created: CreatedResult = try await tower.perform(.ideasCreate, key: "quick-capture|\(title)|\(essence)") {
                IdeaCreateRequest(requestID: $0, kind: "idea", title: title, essence: essence)
            }
            guard opening == self.opening else { return }
            savedIdeaID = (created.pendingAction ?? 0) > 0 ? 0 : Int(created.id)
            state = .saved
        } catch {
            finish(opening, error: "Failed to save idea: \(error.localizedDescription)")
        }
    }

    private func finish(_ opening: Int, error: String) {
        guard opening == self.opening else { return }
        self.error = error
        state = .editing
    }

    /// The first non-empty line, trimmed and cut to 80 characters; nil for
    /// white space only.
    static func title(of text: String) -> String? {
        text.split(whereSeparator: \.isNewline)
            .lazy
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .first { !$0.isEmpty }
            .map { String($0.prefix(80)) }
    }
}

/// The compact floating window opened from the tray or the global ⌃⌥D.
struct QuickCaptureView: View {
    /// The window scene id, shared by the `Window` declaration and every
    /// `openWindow` call site in `WatchtowerApp`.
    static let sceneID = "quick-capture"

    @Environment(AppState.self) private var appState
    @Environment(\.dismiss) private var dismiss
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        QuickCaptureContent(
            mic: appState.dictationMic.controller,
            tower: { appState.screenTower },
            close: { dismiss() },
            openIdea: { id in
                // Same "leave the tray, come back as a normal app" move the
                // tray's own "Open Watchtower" action makes — quick capture
                // may have been triggered while the app had no visible window.
                ActivationPolicyDecision.becomeRegularAndActivate()
                openWindow(id: TrayAppDelegate.mainWindowSceneID)
                appState.navigateToIdea(id)
                dismiss()
            }
        )
    }
}

/// What the window shows, apart from the app's environment, so tests host it.
struct QuickCaptureContent: View {
    private let mic: DictationMicController
    private let tower: () -> (any TowerSending)?
    private let close: () -> Void
    private let openIdea: (Int) -> Void

    @State private var viewModel: QuickCaptureViewModel
    @State private var anchor = WindowAnchor()
    @FocusState private var editorFocused: Bool

    private static let editorHeight: CGFloat = 120

    init(
        mic: DictationMicController,
        tower: @escaping () -> (any TowerSending)?,
        close: @escaping () -> Void,
        openIdea: @escaping (Int) -> Void
    ) {
        self.mic = mic
        self.tower = tower
        self.close = close
        self.openIdea = openIdea
        _viewModel = State(initialValue: QuickCaptureViewModel(
            preference: mic.dictation.preference, startDictation: mic.startInTarget
        ))
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            Text("New Voice Idea")
                .font(.headline)
            if viewModel.state == .saved {
                savedState
            } else {
                editor
            }
            if let error = viewModel.error {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(Tone.error)
            }
        }
        .padding(Spacing.large)
        .frame(width: 360)
        .background(WindowAnchorView(anchor: anchor))
        .onExitCommand {
            if viewModel.closesOnEscape { close() }
        }
        .onAppear {
            viewModel.opened()
            editorFocused = true
            startIfTarget()
        }
        .onDisappear { viewModel.closed() }
        .onChange(of: mic.target.map { ObjectIdentifier($0.view) }) { startIfTarget() }
        .onChange(of: viewModel.state) { _, state in
            // The editor was locked during the save, which takes its focus.
            if state == .editing { editorFocused = true }
        }
        // Confirmation is a courtesy, not a decision point: the window closes
        // itself a beat after a save. A window closed before that cancels it.
        .task(id: viewModel.savedIdeaID) {
            guard viewModel.savedIdeaID != nil, (try? await Task.sleep(for: .seconds(2))) != nil else { return }
            close()
        }
    }

    private var editor: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            TextEditor(text: $viewModel.text)
                .font(.body)
                .focused($editorFocused)
                .disabled(viewModel.state == .saving)
                .scrollContentBackground(.hidden)
                .overlay(alignment: .topLeading) {
                    if viewModel.text.isEmpty {
                        Text("Say what’s on your mind")
                            .foregroundStyle(.tertiary)
                            .padding(.leading, TextEditorMetrics.linePadding)
                            .allowsHitTesting(false)
                            .accessibilityHidden(true)
                    }
                }
                .accessibilityLabel("Say what’s on your mind")
                .padding(Spacing.compact)
                .frame(height: Self.editorHeight)
                .background(Surface.text, in: RoundedRectangle(cornerRadius: Radius.control))
                .overlay(RoundedRectangle(cornerRadius: Radius.control).stroke(.separator, lineWidth: Stroke.hairline))
            HStack(spacing: Spacing.regular) {
                Spacer()
                Button("Discard", action: close)
                    .buttonStyle(.kitSecondary)
                // Always on: text still being composed is not in `text` yet.
                Button("Save", action: save)
                    .buttonStyle(.kitPrimary)
                    .keyboardShortcut(.return, modifiers: .command)
            }
            .disabled(viewModel.state == .saving)
        }
    }

    private var savedState: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            let ideaID = viewModel.savedIdeaID ?? 0
            Text(ideaID > 0 ? "Saved ✓" : "Queued for your always-on hub ✓")
                .foregroundStyle(Tone.success)
            if ideaID > 0 {
                Button("Open Ideas") { openIdea(ideaID) }
                    .buttonStyle(.kitSecondary)
            }
        }
    }

    /// The controller's target is this window's: its only text is the editor.
    private func startIfTarget() {
        guard let window = anchor.view?.window, mic.target?.view.window === window else { return }
        viewModel.editorIsTarget()
    }

    /// The press ends dictation at once. Text still being composed is not in
    /// `text`, and losing the focus does not put it there: it is read here,
    /// and written back in the task, because SwiftUI overwrites `text` with
    /// the older one when it is set inside a button's action.
    private func save() {
        let window = anchor.view?.window
        let editor = window?.firstResponder as? NSTextView
        window?.makeFirstResponder(nil)
        let composing = editor?.hasMarkedText() == true
        let shown = editor?.string
        if composing { editor?.inputContext?.discardMarkedText() }
        Task {
            await viewModel.save(
                tower: tower(),
                endEditing: {
                    guard composing, let shown else { return }
                    viewModel.text = shown
                    editor?.unmarkText()
                },
                nextTurn: { await withCheckedContinuation { turn in DispatchQueue.main.async { turn.resume() } } }
            )
        }
    }
}

/// `NSTextView`'s own space before a line, where the placeholder starts.
private enum TextEditorMetrics {
    static let linePadding: CGFloat = 5
}

/// A view of the window, held weakly: the window owns the state that holds this.
@MainActor
private final class WindowAnchor {
    weak var view: NSView?
}

private struct WindowAnchorView: NSViewRepresentable {
    let anchor: WindowAnchor

    func makeNSView(context: Context) -> NSView {
        let view = NSView()
        anchor.view = view
        return view
    }

    func updateNSView(_ nsView: NSView, context: Context) {}
}
