import SwiftUI
import AppKit
import WatchtowerCore
import ChatUI

/// The New Target sheet (quiet start, part 3, screen 6): one multiline editor
/// and three buttons, each named with its key — what a button does is its
/// tooltip (D11). **Create** (Enter) saves the target as written, with no AI
/// (TGT-BRIEF-02); **Brainstorm** (⌘Enter) creates it the same way, then opens
/// its chat; **Split into several…** proposes several targets from the text.
/// Shift+Enter inserts a newline. The writes live in `TargetCreationModel`,
/// the text split in the Core type `TargetComposerLogic`.
struct CreateTargetSheet: View {
    @Environment(AppState.self) private var appState
    @Environment(\.dismiss) private var dismiss

    static let placeholder = "What needs to happen? The first line becomes the title."
    static let createHelp = "Save the target as written"
    static let brainstormHelp = "Create the target, then answer up to three questions about it"
    static let splitHelp = "Propose several targets from this text. You choose which to create"

    var prefill: TargetPrefill? = nil
    /// Where the sheet was opened from: it decides where the owner lands
    /// (`TargetCreationLanding`).
    let origin: TargetCreationLanding.Origin
    /// Fires after the target was created, before the owner is taken
    /// anywhere, with the button that made it.
    var onCreated: ((Target, TargetCreationLanding.Action) -> Void)?

    @State private var text: String = ""
    /// This sheet's model, made at its first press: it holds the one reason
    /// shown under the field and makes at most one target.
    @State private var creation: TargetCreationModel?
    @State private var showExtractSheet = false
    @State private var extractedResult: TargetExtractResult?
    /// True only while THIS sheet instance is the one that started the
    /// in-flight extraction — gates the `phase` transition handler below
    /// so a sheet never reacts to a result/error started by a different
    /// CreateTargetSheet instance elsewhere in the app.
    @State private var awaitingOwnExtraction = false

    private var isCreating: Bool { creation?.isCreating ?? false }
    /// Saving, or saved and closing: a press now would make a second target.
    private var isLocked: Bool { isCreating || (creation?.isDone ?? false) }
    private var isBlank: Bool { text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }

    var body: some View {
        VStack(spacing: 0) {
            sheetHeader
            Divider()
            VStack(alignment: .leading, spacing: 10) {
                composerEditor
                sourceInfo
                errorRow
                actionRow
            }
            .padding()
        }
        .frame(width: 520)
        .onAppear { applyPrefill() }
        // A create being saved is not walked away from: its target would
        // appear with nobody shown where.
        .interactiveDismissDisabled(isCreating)
        .sheet(isPresented: $showExtractSheet) {
            if let result = extractedResult {
                ExtractPreviewSheet(
                    proposed: result.extracted,
                    omittedCount: result.omittedCount,
                    notes: result.notes,
                    onCreateSelected: { _ in
                        dismiss()
                    }
                )
            }
        }
        .onChange(of: appState.targetExtractCenter.phase) { _, phase in
            guard awaitingOwnExtraction else { return }
            switch phase {
            case .ready:
                awaitingOwnExtraction = false
                if let result = appState.targetExtractCenter.result {
                    extractedResult = result
                    showExtractSheet = true
                    // The sheet now owns a copy; clear the Center so the global
                    // capsule doesn't also offer the same result.
                    appState.targetExtractCenter.dismiss()
                }
            case .empty, .failed:
                // Hand off to the global capsule (friendly message + retry).
                awaitingOwnExtraction = false
            case .idle, .extracting:
                break
            }
        }
    }

    private var sheetHeader: some View {
        HStack {
            Text("New Target")
                .font(.headline)
            Spacer()
            if isCreating {
                ProgressView().controlSize(.small)
                    .padding(.trailing, 8)
            }
            Button("Cancel") { dismiss() }
                .buttonStyle(.plain)
                .foregroundStyle(.secondary)
                .keyboardShortcut(.cancelAction)
                .disabled(isCreating)
        }
        .padding(.horizontal)
        .padding(.vertical, 12)
    }

    private var composerEditor: some View {
        ZStack(alignment: .topLeading) {
            EditorPlaceholder(isEmpty: text.isEmpty) {
                Text(Self.placeholder)
                    .foregroundStyle(.tertiary)
                    .padding(.horizontal, 9)
                    .padding(.vertical, 8)
            }
            ComposerTextInput(
                text: $text,
                onCreate: { submit(.create) },
                onBrainstorm: { submit(.brainstorm) }
            )
            .padding(4)
        }
        .frame(height: 180)
        .background(Color(nsColor: .textBackgroundColor))
        .clipShape(RoundedRectangle(cornerRadius: 8))
    }

    /// Screen 6: Split into several… on the left, Brainstorm and the
    /// prominent Create on the right, each with its key.
    private var actionRow: some View {
        HStack(spacing: Spacing.regular) {
            splitButton
            Spacer()
            // ⌘Return is this button's own key: the editor's NSTextView does
            // not consume it, so it fires while the editor has the keyboard.
            Button { submit(.brainstorm) } label: { keyLabel("Brainstorm", key: "⌘↩") }
                .buttonStyle(.kitSecondary)
                .keyboardShortcut(.return, modifiers: .command)
                .accessibilityLabel("Brainstorm")
                .help(Self.brainstormHelp)
            // Return reaches Create through the editor (`ComposerTextInput`).
            Button { submit(.create) } label: { keyLabel("Create", key: "↩") }
                .buttonStyle(.kitPrimary)
                .accessibilityLabel("Create")
                .help(Self.createHelp)
        }
        // Never disabled for an empty field: a phrase still being dictated
        // is not in the binding yet, and a blank text creates nothing anyway.
        .disabled(isLocked)
    }

    private func keyLabel(_ title: String, key: String) -> some View {
        HStack(spacing: Spacing.compact) {
            Text(title)
            Text(key).opacity(0.7)
        }
    }

    private var splitButton: some View {
        let center = appState.targetExtractCenter
        let isExtracting = center.phase == .extracting
        return Button {
            Task { await runExtract() }
        } label: {
            if isExtracting && awaitingOwnExtraction {
                HStack(spacing: Spacing.compact) {
                    ProgressView().controlSize(.small)
                    Text("Splitting…")
                }
            } else {
                Text("Split into several…")
            }
        }
        .buttonStyle(.kitQuiet)
        .disabled(isExtracting)
        .help(
            isExtracting && !awaitingOwnExtraction
                ? "Another text is being split. Wait for it to finish"
                : Self.splitHelp
        )
    }

    @ViewBuilder
    private var sourceInfo: some View {
        if let prefill, prefill.sourceType != "manual" {
            HStack(spacing: 4) {
                Image(systemName: sourceIcon(prefill.sourceType))
                    .foregroundStyle(.secondary)
                Text("From \(prefill.sourceType) #\(prefill.sourceID)")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
        }
    }

    @ViewBuilder
    private var errorRow: some View {
        if let message = creation?.errorText {
            Text(message)
                .font(.caption)
                .foregroundStyle(.red)
        }
    }

    private func sourceIcon(_ sourceType: String) -> String {
        switch sourceType {
        case "track": return "binoculars"
        case "digest": return "doc.text.magnifyingglass"
        case "briefing": return "sun.max"
        default: return "square.and.pencil"
        }
    }

    /// The prefill's text and intent (as a second paragraph) are the
    /// composer's first text: Create splits them back the same way.
    private func applyPrefill() {
        guard let p = prefill else { return }
        var combined = p.text
        let intentTrimmed = p.intent.trimmingCharacters(in: .whitespacesAndNewlines)
        if !intentTrimmed.isEmpty {
            combined = combined.isEmpty ? intentTrimmed : combined + "\n\n" + intentTrimmed
        }
        text = combined
    }

    /// Create or Brainstorm, from a key or a button. Text still being
    /// composed or dictated is committed first. The row is always written
    /// before anything reaches the assistant (TGT-BRIEF-02); a failed write
    /// keeps the sheet open with the text and the reason.
    private func submit(_ action: TargetCreationLanding.Action) {
        ComposedText.commit()
        let model = model()
        let (written, prefill) = (text, prefill)
        Task {
            let target: Target?
            switch action {
            case .create: target = await model.create(written, prefill: prefill)
            case .brainstorm: target = await model.brainstorm(written, prefill: prefill)
            }
            guard let target else { return }
            onCreated?(target, action)
            dismiss()
            TargetCreationLanding.land(
                TargetCreationLanding.outcome(from: origin, action: action), on: target.id, in: appState
            )
        }
    }

    private func model() -> TargetCreationModel {
        if let creation { return creation }
        let made = TargetCreationModel(
            database: { [appState] in appState.databaseManager }, briefCenter: appState.targetBriefCenter
        )
        creation = made
        return made
    }

    /// "Split into several…": the extraction, unchanged but for its name.
    private func runExtract() async {
        ComposedText.commit()
        guard !isBlank else { return }
        let model = model()
        model.splitStarts()
        guard let runner = ProcessCLIRunner.makeDefault() else {
            model.splitCouldNotStart("watchtower CLI not found in PATH")
            return
        }
        awaitingOwnExtraction = true
        appState.targetExtractCenter.start(text: text, runner: runner)
    }
}

// MARK: - Composer text input
// Enter = Create, ⌘Enter = Brainstorm, Shift+Enter = newline
// (the ChatComposerField/ExpandingTextInput key-handling shape, fixed-height variant).

struct ComposerTextInput: NSViewRepresentable {
    @Binding var text: String
    var onCreate: () -> Void
    var onBrainstorm: () -> Void

    func makeNSView(context: Context) -> NSScrollView {
        let scrollView = NSTextView.scrollableTextView()
        guard let textView = scrollView.documentView as? NSTextView else { return scrollView }

        textView.delegate = context.coordinator
        textView.font = .systemFont(ofSize: NSFont.systemFontSize)
        textView.isRichText = false
        textView.isAutomaticQuoteSubstitutionEnabled = false
        textView.isAutomaticDashSubstitutionEnabled = false
        textView.isAutomaticTextReplacementEnabled = false
        textView.allowsUndo = true
        textView.textContainerInset = NSSize(width: 0, height: 2)
        textView.textContainer?.lineFragmentPadding = 4
        textView.drawsBackground = false
        textView.string = text

        scrollView.hasVerticalScroller = true
        scrollView.autohidesScrollers = true
        scrollView.drawsBackground = false
        scrollView.borderType = .noBorder

        return scrollView
    }

    func updateNSView(_ scrollView: NSScrollView, context: Context) {
        guard let textView = scrollView.documentView as? NSTextView else { return }
        if context.coordinator.sync.replaces(textView, with: text) {
            textView.string = text
        }
    }

    func makeCoordinator() -> Coordinator {
        Coordinator(self)
    }

    final class Coordinator: NSObject, NSTextViewDelegate {
        var parent: ComposerTextInput
        var sync = BoundTextSync()

        init(_ parent: ComposerTextInput) {
            self.parent = parent
        }

        func textDidChange(_ notification: Notification) {
            guard let textView = notification.object as? NSTextView else { return }
            sync.wrote(textView.string)
            parent.text = textView.string
        }

        func textView(_ textView: NSTextView, doCommandBy sel: Selector) -> Bool {
            if sel == #selector(NSResponder.insertNewline(_:)) {
                let event = NSApp.currentEvent
                if event?.modifierFlags.contains(.shift) == true {
                    textView.insertNewlineIgnoringFieldEditor(nil)
                    return true
                }
                if event?.modifierFlags.contains(.command) == true {
                    // Normally taken by the Brainstorm button's ⌘Enter before
                    // it reaches the text view; handled here too so ⌘Enter
                    // can never fall through to a newline or a plain Create.
                    parent.onBrainstorm()
                    return true
                }
                // Plain Enter → Create
                parent.onCreate()
                return true
            }
            return false
        }
    }
}
