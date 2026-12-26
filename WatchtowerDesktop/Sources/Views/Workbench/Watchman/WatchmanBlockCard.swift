import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore

/// Where a card's buttons that settle nothing lead, and how the new state is read after a press.
struct WatchmanBlockLinks {
    var answer: (_ ask: Int64) -> Void = { _ in }
    var decide: (_ item: Int64) -> Void = { _ in }
    /// The board's Work on It for the task.
    var startAgain: WatchmanBlockDesk.Start = { nil }
    var reread: WatchmanBlockDesk.Reread = { nil }
}

/// What holds a blocked task (spec 2026-12-25-watchman-fewer-handoffs, part 3; mockup `watchman-panel-progress`, "A
/// blocked task, opened"): one question or step, the largest text; at most two buttons; the rest folded under Details.
/// The panel's task detail and the journal's row draw the same card.
struct WatchmanBlockCard: View {
    let card: WatchmanBlockDesk.Card
    let desk: WatchmanBlockDesk
    let links: WatchmanBlockLinks
    var calendar: Calendar = .current
    var now = Date()
    /// Its first button is the screen's main one; the journal lists many rows and gives that to one of them.
    var isMain = true
    @State var showsDetails = false
    @FocusState private var writes: Bool
    @AccessibilityFocusState private var asks: Bool

    private var block: WatchmanBlock { card.block }

    var body: some View {
        let draft = desk.draft(card)
        VStack(alignment: .leading, spacing: Spacing.regular) {
            ForEach(Array(block.lines.enumerated()), id: \.offset) { _, line in
                Text(HiddenCharacters.visible(line))
                    .font(.title3.weight(.semibold))
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let several = WatchmanSessionCopy.several(block.lines.count) { note(several) }
            if block.showCommand, !block.command.isEmpty { WatchmanCommandText(text: block.command) }
            if !block.note.isEmpty { note(block.note, failed: block.buttons.contains(.retry)) }
            step(draft)
            if let earlier = desk.earlierFailure(card) {
                WatchmanBlockNotice(notice: earlier)
            } else if let failure = desk.failure(card), failure != block.note {
                // A pull request that cannot be read says so in its note already.
                note(failure, failed: true)
            }
            buttons(draft)
                .disabled(desk.isRunning(card))
            details(draft)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .onChange(of: draft.step) { _, step in
            // The pressed button is gone: the focus goes to what is asked now, never to the button that runs it.
            guard let step, !desk.isRunning(card) else { return }
            asks = step == .allow
            writes = [.deny, .cant, .unblock].contains(step)
        }
    }

    private func note(_ text: String, failed: Bool = false) -> some View {
        Text(HiddenCharacters.visible(text))
            .font(.callout)
            .foregroundStyle(failed ? Tone.error : .secondary)
            .fixedSize(horizontal: false, vertical: true)
    }

    // MARK: - The second press

    /// What a pressed button asks before it runs; Send's field stands there from the start.
    @ViewBuilder private func step(_ draft: WatchmanBlockDesk.Draft) -> some View {
        switch draft.step {
        case .allow:
            if draft.failure == nil { note(WatchmanSessionCopy.allowOnce).accessibilityFocused($asks) }
        case .deny, .cant: field(WatchmanSessionCopy.doInstead, draft)
        case .unblock: field(WatchmanSessionCopy.writeToAgentOptional, draft)
        default:
            if block.buttons.contains(.send), !draft.unread { field(WatchmanSessionCopy.writeToAgent, draft) }
        }
    }

    private func field(_ title: String, _ draft: WatchmanBlockDesk.Draft) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(title).font(.callout).foregroundStyle(.secondary)
            TextField("", text: Binding(get: { draft.note }, set: { desk.setNote($0, on: card) }), axis: .vertical)
                .textFieldStyle(.kit)
                .lineLimit(1...5)
                .accessibilityLabel(title)
                .focused($writes)
                .onSubmit(submit)
                .disabled(desk.isRunning(card))
        }
    }

    /// Return in the field is its main button.
    private func submit() {
        if desk.draft(card).step == nil {
            press(.send)
        } else {
            Task { await desk.confirm(card, reread: links.reread, start: links.startAgain) }
        }
    }

    // MARK: - Buttons

    private struct Choice: Identifiable {
        let title: String
        var isOff = false
        let action: () -> Void
        var id: String { title }
    }

    private func choices(_ draft: WatchmanBlockDesk.Draft) -> [Choice] {
        let confirm = { _ = Task { await desk.confirm(card, reread: links.reread, start: links.startAgain) } }
        let cancel = Choice(title: WatchmanSessionCopy.cancel) { desk.cancel(card) }
        if draft.unread {
            // The press ended and only the new state is read.
            return [Choice(title: WatchmanSessionCopy.tryAgain, isOff: draft.failure == nil, action: confirm)]
        }
        if draft.failure != nil, draft.step != nil { return [Choice(title: WatchmanSessionCopy.tryAgain, action: confirm), cancel] }
        switch draft.step {
        case .allow?, .deny?, .cant?, .unblock?:
            return [Choice(title: WatchmanSessionCopy.confirm(draft.step ?? .allow), action: confirm), cancel]
        default:
            return block.buttons.map { button in
                let isOff = button == .send && WatchmanBlockDesk.trimmed(draft.note).isEmpty
                return Choice(title: WatchmanSessionCopy.button(button), isOff: isOff) { press(button) }
            }
        }
    }

    private func press(_ button: WatchmanBlock.Button) {
        if [.answer, .decide, .startAgain].contains(button) { desk.leave(card) }
        switch button {
        case .answer: links.answer(block.askID)
        case .decide: links.decide(block.itemID)
        default: Task { await desk.press(button, on: card, reread: links.reread, start: links.startAgain) }
        }
    }

    @ViewBuilder private func buttons(_ draft: WatchmanBlockDesk.Draft) -> some View {
        let choices = choices(draft)
        if !choices.isEmpty {
            // Two long titles do not fit side by side in the narrow panel.
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Spacing.regular) {
                    row(choices)
                    if desk.isRunning(card) { ProgressView().controlSize(.small) }
                }
                VStack(alignment: .leading, spacing: Spacing.compact) { row(choices) }
            }
            .controlSize(.small)
        }
    }

    /// The first one is the main one.
    private func row(_ choices: [Choice]) -> some View {
        ForEach(choices) { choice in
            Group {
                if choice.id == choices.first?.id, isMain {
                    Button(choice.title, action: choice.action).buttonStyle(.kitPrimary)
                } else {
                    Button(choice.title, action: choice.action).buttonStyle(.kitSecondary)
                }
            }
            .disabled(choice.isOff)
        }
    }

    // MARK: - Details

    private var hasDetails: Bool {
        card.target > 0 || !block.reason.isEmpty || !block.agentWords.isEmpty || !block.command.isEmpty
    }

    @ViewBuilder private func details(_ draft: WatchmanBlockDesk.Draft) -> some View {
        if hasDetails {
            Button { showsDetails.toggle() } label: {
                HStack(spacing: Spacing.small) {
                    Text(WatchmanSessionCopy.details)
                    Image(systemName: showsDetails ? "chevron.down" : "chevron.right").imageScale(.small)
                }
            }
                .buttonStyle(.plain)
                .font(.callout)
                .foregroundStyle(.secondary)
                .accessibilityValue(showsDetails ? "expanded" : "collapsed")
            if showsDetails {
                if !block.showCommand, !block.command.isEmpty { WatchmanCommandText(text: block.command) }
                if !block.reason.isEmpty { fact(block.reason) }
                if let since = block.since, saysSince(since) {
                    fact(WatchmanSessionCopy.blockedSince(since, now: now, calendar: calendar))
                }
                if !block.agentWords.isEmpty { fact(WatchmanSessionCopy.agentWrote(block.agentWords)) }
                HStack(spacing: Spacing.regular) {
                    Button(WatchmanSessionCopy.copy, action: copy).buttonStyle(.kitSecondary)
                    if card.target > 0, !card.inJournal, !block.buttons.contains(.unblock) {
                        Button(WatchmanSessionCopy.unblockAnyway) { press(.unblock) }
                            .buttonStyle(.kitSecondary)
                            .disabled(desk.isRunning(card) || draft.unread)
                    }
                }
                .controlSize(.small)
            }
        }
    }

    /// A stop's reason says its time already; the day matters only when it is not today.
    private func saysSince(_ since: Date) -> Bool {
        block.itemID == 0 || block.reason.isEmpty || !calendar.isDate(since, inSameDayAs: now)
    }

    private func fact(_ text: String) -> some View {
        Text(HiddenCharacters.visible(text))
            .font(.caption)
            .foregroundStyle(.secondary)
            .textSelection(.enabled)
            .fixedSize(horizontal: false, vertical: true)
    }

    /// As they are, hidden characters too: the stopped command, else the question and the agent's words.
    private func copy() {
        let text = block.command.isEmpty ? (block.lines + [block.agentWords]).filter { !$0.isEmpty }.joined(separator: "\n")
            : block.command
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }
}

/// A stopped command, whole: the owner's yes covers all of it, so what hides or turns the text around is shown.
struct WatchmanCommandText: View {
    let text: String

    var body: some View {
        Text(HiddenCharacters.visible(text))
            .font(.caption.monospaced())
            .textSelection(.enabled)
            .fixedSize(horizontal: false, vertical: true)
            .padding(Spacing.regular)
            .frame(maxWidth: .infinity, alignment: .leading)
            .card()
    }
}

/// How a press ended: "Saved." and, when the agent does not have it yet, when it will; "Already settled.".
struct WatchmanBlockNotice: View {
    let notice: WatchmanBlockDesk.Notice
    /// Runs the start the notice offers; nil: the place has its own button for it (the board's Work on It).
    var startAgain: (() -> Void)?
    var isStarting = false
    var isMain = true

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            if let about = notice.about {
                Text(about).font(.callout).foregroundStyle(.secondary).lineLimit(2).truncationMode(.middle)
            }
            if notice.isFailure {
                Text(HiddenCharacters.visible(notice.headline))
                    .font(.callout)
                    .foregroundStyle(Tone.error)
                    .fixedSize(horizontal: false, vertical: true)
            } else {
                Text(notice.headline).font(.title3.weight(.semibold))
            }
            if let detail = notice.detail {
                Text(detail)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if notice.start != nil, let startAgain {
                HStack(spacing: Spacing.regular) {
                    if isMain {
                        Button(WatchmanSessionCopy.button(.startAgain), action: startAgain).buttonStyle(.kitPrimary)
                    } else {
                        Button(WatchmanSessionCopy.button(.startAgain), action: startAgain).buttonStyle(.kitSecondary)
                    }
                    if isStarting { ProgressView().controlSize(.small) }
                }
                .controlSize(.small)
                .disabled(isStarting)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}
