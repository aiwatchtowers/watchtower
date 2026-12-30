import ChatUI
import SwiftUI
import WatchtowerInterface

/// The Inbox setup's screens over its one model: the owner's words with the
/// guesses (1, 9, B, H, L), the check screen, and what is shown when the setup
/// can't be read (F). The first setup fills the Inbox tab with an open
/// approval always on top (`APPROVAL-01`); in Tune it stands in the chat's
/// place and has no **Just show what waits for me**.
struct InboxSetupView: View {
    let model: InboxSetupViewModel
    let place: InboxSetupViewModel.Place
    var approvals = 0
    var onOpenApprovals: () -> Void = {}
    var notice: InboxFreshStartNotice?
    /// As soon as a save went through: Looks Right or Just show what waits for me.
    var onSaved: () -> Void = {}

    static let question = "What matters to you at work?"
    static let damaged = "Your unsaved words are damaged and can't be shown."

    private static let fieldMinHeight: CGFloat = 120
    private static let fieldMaxHeight: CGFloat = 260
    private static let restingOpacity = 0.6

    var body: some View {
        VStack(spacing: 0) {
            // Outside of what scrolls, so an approval never leaves the sight.
            if let line = approvalsLine {
                inColumn { InboxSetupLine(text: line, button: "Open", onPress: onOpenApprovals) }
                    .padding(.top, Spacing.wide)
                    .padding(.bottom, Spacing.medium)
            }
            if model.screen == .check {
                // It scrolls its own list.
                underTheLine { InboxSetupCheckView(model: model, place: place, onSaved: onSaved) }
                    .frame(maxHeight: .infinity, alignment: .top)
            } else {
                ScrollView { underTheLine { screen } }
            }
        }
        // The app is ending and the last words are on their way out: what is
        // typed now would be lost.
        .disabled(model.isStopped)
        .onChange(of: showsNews, initial: true) { _, shows in
            if shows { model.sawNews(in: place) }
        }
        .accessibilityIdentifier("inbox.setup")
    }

    /// A line of the last save is drawn, and was not before.
    private var showsNews: Bool {
        guard model.hasNews else { return false }
        return switch model.screen {
        case .check: true
        case .words: notes.contains { $0 == model.saveError || $0 == model.changedLine }
        case .loading, .unreadable, .damaged, .drafting: false
        }
    }

    private var approvalsLine: String? { InboxSetupLine.approvals(approvals) }

    private func underTheLine(@ViewBuilder _ screen: () -> some View) -> some View {
        inColumn {
            if let notice { InboxFreshStartLine(notice: notice) }
            screen()
        }
        .padding(.top, approvalsLine == nil ? Spacing.wide : 0)
        .padding(.bottom, Spacing.wide)
    }

    private func inColumn(@ViewBuilder _ content: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: Spacing.medium, content: content)
            .frame(maxWidth: InboxCardColumn<EmptyView>.readableWidth, alignment: .leading)
            .padding(.horizontal, Spacing.page)
            .frame(maxWidth: .infinity)
    }

    @ViewBuilder
    private var screen: some View {
        switch model.screen {
        case .loading:
            ProgressView()
                .controlSize(.small)
                .frame(maxWidth: .infinity)
        case .unreadable(let reason):
            stopped(reason, button: "Try Again") { await model.load() }
        case .damaged:
            stopped(Self.damaged, button: "Start Over") { await model.startOver() }
        case .words, .drafting:
            wordsScreen
        case .check:
            EmptyView()
        }
    }

    /// No field: what would be typed could not be kept.
    private func stopped(_ reason: String, button: String, _ press: @escaping () async -> Void) -> some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            Text(Self.question).inboxSetupTitle()
            InboxSetupNote(text: reason)
            Button(button) { Task { await press() } }
                .buttonStyle(.kitSecondary)
        }
    }

    // MARK: - The words

    /// One place in the tree for both screens, so the field stays the same
    /// one while the AI works.
    private var wordsScreen: some View {
        let isDrafting = model.screen == .drafting
        return VStack(alignment: .leading, spacing: Spacing.medium) {
            Text(Self.question).inboxSetupTitle()
            field
                .disabled(isDrafting)
                .opacity(isDrafting ? Self.restingOpacity : 1)
            ForEach(notes, id: \.self) { InboxSetupNote(text: $0) }
            guesses(isDrafting: isDrafting)
            if isDrafting { working } else { buttons }
        }
    }

    private var field: some View {
        // With an `onEndEditing` a word still being composed goes to the model
        // when the field is taken away (another tab, Open).
        CommentTextEditor(
            text: Bindable(model).words, placeholder: "Type or dictate, in any language",
            minHeight: Self.fieldMinHeight, maxHeight: Self.fieldMaxHeight, cornerRadius: Radius.container,
            onEndEditing: endEditing)
            .accessibilityLabel(Self.question)
    }

    /// Nothing more to do: the model hears every change of the words.
    private func endEditing() {}

    /// Under the field. Too long words take the place of the other reasons:
    /// nothing goes on until they are shorter.
    private var notes: [String] {
        let first = model.tooLongLine ?? model.draftError.map(Self.draftFailure) ?? model.changedLine
        return [first, model.saveError, model.unsavedLine].compactMap { $0 }
    }

    /// `reason` as a sentence, then what became of the words.
    static func draftFailure(_ reason: String) -> String {
        var reason = reason.trimmingCharacters(in: .whitespacesAndNewlines)
        while reason.hasSuffix(".") { reason.removeLast() }
        let end = reason.hasSuffix("!") || reason.hasSuffix("?") ? "" : "."
        return reason.prefix(1).uppercased() + reason.dropFirst() + end + " Your words are kept, and nothing is saved yet."
    }

    @ViewBuilder
    private func guesses(isDrafting: Bool) -> some View {
        let offered = model.guesses.filter { model.mark(of: $0) != false }
        if !offered.isEmpty {
            Text("From your last 14 days. Is this important?")
                .foregroundStyle(.secondary)
                .padding(.top, Spacing.compact)
            VStack(spacing: 0) {
                ForEach(offered, id: \.self) { guess in
                    InboxGuessRow(guess: guess, isImportant: model.mark(of: guess) == true) { model.setMark($0, for: guess) }
                }
            }
            .disabled(isDrafting)
            .opacity(isDrafting ? Self.restingOpacity : 1)
        }
    }

    private var working: some View {
        HStack(spacing: Spacing.regular) {
            ProgressView().controlSize(.small)
            Text("Making your rules…").foregroundStyle(.secondary)
            Button("Cancel") { model.cancelDraft() }
                .buttonStyle(.kitSecondary)
        }
    }

    /// Wraps in a narrow pane.
    private var buttons: some View {
        FlowLayout(spacing: Spacing.regular) {
            Button(model.draftError == nil ? "Set Up Inbox" : "Try Again") {
                ComposedText.commit()
                model.setUp()
            }
            .buttonStyle(.kitPrimary)
            .disabled(!model.canSetUp)
            if model.canSaveGuesses {
                Button("Save My Guesses") {
                    ComposedText.commit()
                    model.saveGuesses()
                }
                .buttonStyle(.kitSecondary)
            }
            // Skipping touches no rules, so not over those made elsewhere.
            if place == .first, !model.isDone {
                Button(model.skipTitle) {
                    ComposedText.commit()
                    Task { await model.skip(onSaved: onSaved) }
                }
                .buttonStyle(KitQuietButtonStyle(label: .secondary))
            }
        }
        .disabled(model.isSaving)
    }
}
