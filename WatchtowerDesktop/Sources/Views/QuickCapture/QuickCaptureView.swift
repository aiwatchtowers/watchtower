import AppKit
import ChatUI
import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// Screen-local state of the "New Voice Idea" window: a plain text the user
/// types or speaks to macOS dictation, saved as one idea. The app owns the one
/// model, not the window's content: a save may fail after its window closed, and
/// SwiftUI may build new content for the next opening
/// (docs/superpowers/specs/2026-12-22-macos-dictation-design.md, S3).
@MainActor
@Observable
final class QuickCaptureViewModel {
    enum State: Equatable { case editing, saving, saved }

    /// What a press of Save took from the window.
    struct Draft {
        let title: String
        let essence: String
        fileprivate let opening: Int
    }

    /// What the editor shows, text still being composed included.
    var text = ""
    private(set) var state = State.editing
    private(set) var error: String?
    /// 0: queued for the always-on hub, which gives the idea its id.
    private(set) var savedIdeaID: Int?
    /// A new value gives the editor the keyboard: at each opening, and after
    /// a Save that did not end in an idea.
    private(set) var focusRequest = 0
    /// Tells a save that outlived its window from the opening on screen.
    private(set) var opening = 0

    @ObservationIgnored private let preference: () -> Int?
    @ObservationIgnored private let startDictation: () -> Bool
    /// This opening has not tried to start dictation yet.
    @ObservationIgnored private var startPending = false
    @ObservationIgnored private var isOpen = false
    /// Saves that failed after their window closed, oldest first, not shown yet.
    @ObservationIgnored private var unshown: [(essence: String, error: String)] = []

    init(preference: @escaping () -> Int?, startDictation: @escaping () -> Bool) {
        self.preference = preference
        self.startDictation = startDictation
    }

    convenience init(mic: DictationMicController) {
        self.init(preference: mic.dictation.preference, startDictation: mic.startInTarget)
    }

    /// Begins an opening; its number is for `closed`.
    @discardableResult
    func opened() -> Int {
        reset()
        isOpen = true
        startPending = true
        focusRequest += 1
        showFailedSaves()
        return opening
    }

    /// Ends that opening. Old content may disappear after new content has
    /// appeared: it must not close the newer opening.
    func closed(_ opening: Int) {
        guard opening == self.opening else { return }
        reset()
        isOpen = false
        startPending = false
    }

    /// The model outlives the window, so nothing of the last opening may stay
    /// but the text of a save that failed after it.
    private func reset() {
        opening += 1
        text = ""
        state = .editing
        error = nil
        savedIdeaID = nil
    }

    /// The editor has the keyboard: starts dictation, once per opening and
    /// only when it is known to be on. Otherwise macOS could open its own
    /// window over a user who only wants to type. A refused start stays due.
    func editorIsTarget() {
        guard startPending else { return }
        startPending = preference() == 1 && !startDictation()
    }

    /// People press Esc to end macOS dictation; it must not drop their text.
    var closesOnEscape: Bool { state == .editing && Self.title(of: text) == nil }

    /// The press of Save. The text is taken here, so closing the window right
    /// after loses nothing, and words macOS types later are not added. nil
    /// when there is nothing to send: no text, or a save is still pending.
    func startSaving() -> Draft? {
        guard state == .editing else { return nil }
        guard let title = Self.title(of: text) else {
            fail(Self.nothingToSave)
            return nil
        }
        state = .saving
        error = nil
        return Draft(title: title, essence: text, opening: opening)
    }

    /// Go writes the idea (`ideas.create`). The press's key is the idea's
    /// text: Save again after a failure with no answer re-sends the same
    /// request_id, so a first send that landed is not saved twice.
    func send(_ draft: Draft, through tower: (any TowerSending)?) async {
        do {
            guard let tower else { throw TowerWriteError(TowerText.daemonDown) }
            let created: CreatedResult = try await tower.perform(
                .ideasCreate, key: "quick-capture|\(draft.title)|\(draft.essence)"
            ) {
                IdeaCreateRequest(requestID: $0, kind: "idea", title: draft.title, essence: draft.essence)
            }
            guard draft.opening == opening else { return }
            savedIdeaID = (created.pendingAction ?? 0) > 0 ? 0 : Int(created.id)
            state = .saved
        } catch {
            let message = "Failed to save idea: \(error.localizedDescription)"
            if draft.opening == opening {
                // What Save tried to send, without a phrase macOS typed again since.
                text = draft.essence
                fail(message)
            } else {
                unshown.append((draft.essence, message))
            }
            showFailedSaves()
        }
    }

    /// Puts texts whose save failed after their window closed above what the
    /// editor holds. A closed window, a pending save or a saved idea on screen
    /// makes them wait: the next opening shows them. An error of this opening's
    /// own save stays, below theirs like its text.
    private func showFailedSaves() {
        guard isOpen, state == .editing, !unshown.isEmpty else { return }
        var errors: [String] = []
        for message in unshown.map(\.error) + [error].compactMap(\.self)
        where message != Self.nothingToSave && !errors.contains(message) {
            errors.append(message)
        }
        let typed = Self.title(of: text) == nil ? [] : [text]
        text = (unshown.map(\.essence) + typed).joined(separator: "\n\n")
        unshown = []
        fail(errors.joined(separator: "\n"))
    }

    private static let nothingToSave = "Nothing to save."

    /// The user has an error to read, so dictation no longer starts by itself.
    private func fail(_ error: String) {
        self.error = error
        state = .editing
        startPending = false
        focusRequest += 1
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

    /// The app's one model; see `QuickCaptureViewModel`.
    let viewModel: QuickCaptureViewModel

    @Environment(AppState.self) private var appState
    @Environment(\.dismiss) private var dismiss
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        QuickCaptureContent(
            viewModel: viewModel,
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

    private let viewModel: QuickCaptureViewModel
    /// The opening this content began.
    @State private var opening: Int?
    @State private var anchor = WindowAnchor()

    private static let editorHeight: CGFloat = 120
    private static let placeholder = "Say what’s on your mind"

    init(
        viewModel: QuickCaptureViewModel,
        mic: DictationMicController,
        tower: @escaping () -> (any TowerSending)?,
        close: @escaping () -> Void,
        openIdea: @escaping (Int) -> Void
    ) {
        self.mic = mic
        self.tower = tower
        self.close = close
        self.openIdea = openIdea
        self.viewModel = viewModel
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
        .onExitCommand(perform: escape)
        .onAppear { opening = viewModel.opened() }
        .onDisappear { if let opening { viewModel.closed(opening) } }
        .onChange(of: mic.target.map { ObjectIdentifier($0.view) }) { startIfTarget() }
        // An opening whose editor already is the target: if the scene keeps
        // the view and its focus, the line above sees no change. No test covers
        // this line; in a test window a new opening always changes the target.
        .onChange(of: viewModel.focusRequest) { startIfTarget() }
        // Confirmation is a courtesy, not a decision point: the window closes
        // itself a beat after a save. A window closed before that cancels it.
        .task(id: viewModel.savedIdeaID) {
            guard viewModel.savedIdeaID != nil, (try? await Task.sleep(for: .seconds(2))) != nil else { return }
            close()
        }
    }

    /// Old content may still be there when the next opening begins: what its
    /// editor writes late must not replace the new opening's text.
    private var text: Binding<String> {
        Binding(get: { viewModel.text }, set: { [opening] text in
            if opening == viewModel.opening { viewModel.text = text }
        })
    }

    private var editor: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            QuickCaptureEditor(
                text: text, label: Self.placeholder, opening: viewModel.opening,
                focusRequest: viewModel.focusRequest, onEscape: escape
            )
                .disabled(viewModel.state == .saving)
                .overlay(alignment: .topLeading) {
                    if viewModel.text.isEmpty {
                        Text(Self.placeholder)
                            .foregroundStyle(.tertiary)
                            .padding(.leading, QuickCaptureEditor.linePadding)
                            .allowsHitTesting(false)
                            .accessibilityHidden(true)
                    }
                }
                .padding(Spacing.compact)
                .frame(height: Self.editorHeight)
                .background(Surface.text, in: RoundedRectangle(cornerRadius: Radius.control))
                .overlay(RoundedRectangle(cornerRadius: Radius.control).stroke(.separator, lineWidth: Stroke.hairline))
            HStack(spacing: Spacing.regular) {
                Spacer()
                Button("Discard", action: close)
                    .buttonStyle(.kitSecondary)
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

    private func escape() {
        if viewModel.closesOnEscape { close() }
    }

    /// The press takes the text and ends dictation at once, also with nothing
    /// to save: the failure then gives the focus back a turn later. Composed
    /// text becomes ordinary text first: losing the keyboard does not do that.
    private func save() {
        guard viewModel.state == .editing else { return }
        let draft = viewModel.startSaving()
        let window = anchor.view?.window
        (window?.firstResponder as? NSTextView)?.endComposition()
        window?.makeFirstResponder(nil)
        guard let draft else { return }
        let tower = tower()
        Task { await viewModel.send(draft, through: tower) }
    }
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
