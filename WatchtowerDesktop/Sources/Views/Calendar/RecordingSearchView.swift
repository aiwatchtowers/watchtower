import DesignKit
import SwiftUI
import WatchtowerCore

/// The top of the Meetings list, the same over the schedule and the search.
struct MeetingsHeader: View {
    /// nil = nothing to search in, so no magnifier.
    let search: RecordingSearchModel?

    var body: some View {
        HStack(spacing: Spacing.compact) {
            Image(systemName: "calendar")
                .foregroundStyle(.blue)
            Text("Meetings")
                .font(.title2)
                .fontWeight(.bold)
            Spacer()
            if let search {
                Button {
                    if search.isOpen { search.close() } else { search.open() }
                } label: {
                    Image(systemName: "magnifyingglass")
                }
                .buttonStyle(.kitIcon(isOn: search.isOpen))
                .help(search.isOpen ? "Close the search" : "Search recordings")
                .accessibilityLabel("Search recordings")
                .accessibilityAddTraits(search.isOpen ? .isSelected : [])
            }
            MeetingRecordButton(eventID: nil, title: nil)
        }
        .padding(.horizontal)
        .padding(.top, Spacing.medium)
        .padding(.bottom, Spacing.regular)
    }
}

/// The recordings by day, with the search over them while `model.isOpen`, and
/// the open recording on the right.
struct RecordingSearchView: View {
    @Bindable var model: RecordingSearchModel
    /// Opens the event of a recording; nil = there is no schedule to open it in.
    let onOpenEvent: ((CalendarQueries.EventLink) -> Void)?
    /// Between two quiet refreshes; a test replaces it.
    var pause: @Sendable () async throws -> Void = { try await Task.sleep(for: .seconds(15)) }

    @Environment(AppState.self) private var appState
    @State private var isFilterShown = false
    @State private var paneKeyboard = PaneKeyboard()

    private static let chipMaxWidth: CGFloat = 160
    /// Filter, its chips and Ask AI are one height, so they share a line.
    private static let optionHeight: CGFloat = 20

    var body: some View {
        HStack(spacing: 0) {
            VStack(spacing: 0) {
                MeetingsHeader(search: model)
                if model.isOpen {
                    searchRows
                }
                content
            }
            .frame(minWidth: 300, idealWidth: 350)

            if let id = model.openRecordingID {
                Divider()
                RecordingDetailView(
                    transcriptID: id,
                    onDeleted: {
                        if model.openRecordingID == id { model.closeRecording(afterDelete: true) }
                        model.recordingWritten()
                        refreshQuietly()
                    },
                    onChanged: {
                        model.recordingWritten()
                        refreshQuietly(peopleChanged: true)
                    },
                    onOpenEvent: onOpenEvent,
                    onClose: closePane
                )
                .id(id)
                .frame(minWidth: 400, idealWidth: 500)
                .background(PaneKeyboardProbe(keyboard: paneKeyboard))
                .transition(.move(edge: .trailing).combined(with: .opacity))
            }
        }
        .animation(Motion.panel, value: model.openRecordingID)
        .onExitCommand { Self.escape(isFilterShown: &isFilterShown, model: model) }
        .onChange(of: appState.meetingRecorderCenter.savedTick) { _, _ in refreshQuietly() }
        // Other processes write recordings too (a recap, a rename, a sync).
        .task {
            await model.refresh(peopleChanged: true, quietly: true)
            while !Task.isCancelled {
                do { try await pause() } catch { return }
                await model.refresh(quietly: true)
            }
        }
    }

    /// Esc closes the Filter window first, then the search.
    static func escape(isFilterShown: inout Bool, model: RecordingSearchModel) {
        if isFilterShown {
            isFilterShown = false
        } else if model.isOpen {
            model.close()
        }
    }

    private func closePane() { model.closeRecording() }

    /// Not asked for by a press, so an error on screen stays while it reads.
    private func refreshQuietly(peopleChanged: Bool = false) {
        Task { await model.refresh(peopleChanged: peopleChanged, quietly: true) }
    }

    // MARK: - Search rows

    private var searchRows: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            HStack(spacing: Spacing.compact) {
                Image(systemName: "magnifyingglass")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .accessibilityHidden(true)
                SearchField(
                    text: $model.text, placeholder: "Word, person or title", focusesOnAppear: true,
                    focusRequest: model.fieldFocusTick
                ) { model.fieldYieldsKeyboard && paneKeyboard.isInATextOutsideThePane(in: $0) }
                    .frame(height: ListLayout.lineMinHeight)
                if !model.text.isEmpty {
                    Button {
                        model.text = ""
                    } label: {
                        Image(systemName: "xmark.circle.fill")
                            .foregroundStyle(.secondary)
                    }
                    .buttonStyle(.plain)
                    .help("Clear the text")
                    .accessibilityLabel("Clear the text")
                }
            }
            .padding(.horizontal, Spacing.regular)
            .padding(.vertical, Spacing.tight)
            .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.control, style: .continuous))

            HStack(alignment: .top, spacing: Spacing.regular) {
                FlowLayout(spacing: Spacing.compact) {
                    filterButton
                    ForEach(chips) { filterChip($0) }
                }
                Spacer(minLength: 0)
                if let line = askAILine {
                    askAILink(line)
                }
            }
        }
        .padding(.horizontal)
        .padding(.bottom, Spacing.regular)
    }

    private var filterButton: some View {
        Button {
            isFilterShown.toggle()
        } label: {
            HStack(spacing: Spacing.small) {
                Text("Filter").font(.caption)
                Image(systemName: "chevron.down")
                    .font(.system(size: IconSize.chevron, weight: .semibold))
            }
        }
        .buttonStyle(.kitQuiet)
        .controlSize(.small)
        .help("Filter by date, person and kind of recording")
        .popover(isPresented: $isFilterShown, arrowEdge: .bottom) {
            RecordingFilterPopover(model: model).popoverSurface()
        }
        // The word, not the button's invisible edge, is flush with the field.
        .padding(.leading, -Spacing.regular)
    }

    private var chips: [RecordingSearchFilters.Chip] {
        model.filters.chips(calendar: .autoupdatingCurrent, locale: .autoupdatingCurrent)
    }

    private func filterChip(_ chip: RecordingSearchFilters.Chip) -> some View {
        Button {
            model.filters = chip.removing(from: model.filters)
        } label: {
            HStack(spacing: Spacing.small) {
                CappedWidth(maxWidth: Self.chipMaxWidth) {
                    Text(chip.label).font(.caption).lineLimit(1)
                }
                Image(systemName: "xmark")
                    .font(.system(size: IconSize.chevron, weight: .semibold))
            }
            .foregroundStyle(Color.accentColor)
            .padding(.horizontal, Spacing.regular)
            .frame(minHeight: Self.optionHeight)
            .background(Color.accentColor.opacity(ChipTint.fillOpacity), in: Capsule())
            .contentShape(Capsule())
        }
        .buttonStyle(.plain)
        .help("Remove filter: \(chip.label)")
        .accessibilityLabel("Remove filter: \(chip.label)")
    }

    // MARK: - Ask AI

    /// The typed text and the filters' names only, nothing from a recording;
    /// nil hides Ask AI, because the chat cannot see private ones (MEETPRIV-02).
    private var askAILine: String? {
        model.filters.askAILine(text: model.text, calendar: .autoupdatingCurrent, locale: .autoupdatingCurrent)
    }

    private func askAILink(_ line: String) -> some View {
        Button {
            askAI(line)
        } label: {
            HStack(spacing: Spacing.tight) {
                Text("Ask AI")
                Image(systemName: "arrow.up.right").imageScale(.small)
            }
            .font(.caption)
        }
        .buttonStyle(.link)
        .frame(minHeight: Self.optionHeight)
        .help("Open the chat with this search in its message field")
        .accessibilityLabel("Ask AI")
    }

    /// Puts the line under what the composer holds. The owner sends it.
    private func askAI(_ line: String) {
        if !line.isEmpty {
            appState.openHelpChat(prefill: line)
        } else if !appState.isHelpChatShown {
            appState.toggleHelpChat()
        }
    }

    // MARK: - Content

    @ViewBuilder private var content: some View {
        if !model.sections.isEmpty {
            if model.state == .failed { errorLine }
            rows
        } else {
            switch model.state {
            case .loading, .rows:
                emptyState("Loading recordings…") { ProgressView().controlSize(.small) }
            case .failed:
                emptyState(Self.failedText, button: "Try again", action: tryAgain) { EmptyView() }
            case .nothingFound:
                if model.hasRecordings == false, model.text.isEmpty, model.filters.isEmpty {
                    emptyState("No recordings yet") { EmptyView() }
                } else {
                    let line = askAILine
                    emptyState(
                        "No recordings match",
                        detail: line == nil ? "Try fewer words." : "Try fewer words, or ask the chat.",
                        button: line == nil ? nil : "Ask AI",
                        action: { askAI(line ?? "") },
                        extra: { EmptyView() })
                }
            }
        }
    }

    private static let failedText = "Couldn't search recordings"

    private func tryAgain() {
        Task { await model.refresh() }
    }

    private func emptyState(
        _ title: String,
        detail: String = "",
        button: String? = nil,
        action: @escaping () -> Void = {},
        @ViewBuilder extra: () -> some View
    ) -> some View {
        FeatureEmptyState(
            copy: EmptyStateCopy(
                icon: "waveform", title: title, landsHere: detail, feature: nil,
                primaryAction: button.map { .tabAction(label: $0) }),
            readiness: nil, syncLine: nil, turnOnError: nil, isTurningOn: false,
            onAction: { _ in action() },
            extra: extra)
    }

    /// Over the rows of the last good search.
    private var errorLine: some View {
        HStack(spacing: Spacing.regular) {
            Text(Self.failedText).font(.caption).foregroundStyle(Tone.error)
            Spacer(minLength: 0)
            Button("Try again", action: tryAgain)
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
        .padding(.horizontal)
        .padding(.bottom, Spacing.regular)
    }

    private var rows: some View {
        ScrollView {
            LazyVStack(alignment: .leading, spacing: Spacing.regular) {
                ForEach(lines) { line in
                    VStack(alignment: .leading, spacing: 0) {
                        switch line {
                        case let .day(section, isFirst): dayHeader(section, isFirst: isFirst)
                        case .recording(let found): row(found)
                        }
                    }
                }
            }
            .padding()
        }
    }

    /// One view of the lazy list: it needs one per element (#2997).
    private enum Line: Identifiable {
        case day(RecordingSearchModel.Section, isFirst: Bool)
        case recording(RecordingSearchModel.Row)

        enum Key: Hashable {
            case day(Date)
            case recording(Int64)
        }

        var id: Key {
            switch self {
            case .day(let section, _): .day(section.id)
            case .recording(let row): .recording(row.id)
            }
        }
    }

    private var lines: [Line] {
        let first = model.sections.first?.id
        return model.sections.flatMap { section in
            [.day(section, isFirst: section.id == first)] + section.rows.map(Line.recording)
        }
    }

    private func dayHeader(_ section: RecordingSearchModel.Section, isFirst: Bool) -> some View {
        Text(section.label)
            .font(.headline)
            .foregroundStyle(Calendar.current.isDateInToday(section.id) ? .primary : .secondary)
            .padding(.top, isFirst ? 0 : Spacing.medium)
            .accessibilityAddTraits(.isHeader)
    }

    private func row(_ row: RecordingSearchModel.Row) -> some View {
        let isSelected = model.openRecordingID == row.id
        return Button {
            model.openRecordingID = row.id
        } label: {
            MeetingRecordingRow(item: row.item, isSelected: isSelected, titleMatches: row.titleMatches, place: row.place)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(isSelected ? .isSelected : [])
        // A row that left before its task ran must not report itself as shown.
        .task {
            guard !Task.isCancelled else { return }
            await model.rowAppeared(row.id)
        }
        .onDisappear { model.rowDisappeared(row.id) }
    }
}
