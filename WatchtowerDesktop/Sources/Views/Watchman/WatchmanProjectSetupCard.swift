import DesignKit
import SwiftUI
import WatchtowerCore

/// "Three things for acme-web": who approves, who merges and the goal,
/// asked once per project. Draws nothing once the project has its own merge choice and no
/// failed Save is left to show (`WatchmanProjectSetupModel.showsCard`).
struct WatchmanProjectSetupCard: View {
    let workbenchID: Int64
    @Environment(AppState.self) private var appState

    var body: some View {
        if let model = appState.watchmanCenter?.setup(workbench: workbenchID) {
            WatchmanProjectSetupCardContent(model: model)
                .task { await model.load() }
                .id(workbenchID)
        }
    }
}

/// The card over one model, so the design shots and tests draw it on
/// fixture rows.
struct WatchmanProjectSetupCardContent: View {
    let model: WatchmanProjectSetupModel

    private typealias Copy = WatchmanSetupCopy
    /// Wide enough for the three merge segments on one line.
    static let maxWidth: CGFloat = 720

    var body: some View {
        // The stack is there while the card is hidden: it keeps the caller's
        // task alive, and only leaving the view makes it disappear.
        VStack(spacing: 0) {
            if model.showsCard, let name = model.name {
                card { questions(name) }
            } else if model.rows == nil, !model.isGone, let error = model.readError {
                card { failure(error) }
            }
        }
        .onDisappear { model.leaveCard() }
    }

    private func card(@ViewBuilder _ content: () -> some View) -> some View {
        let shape = RoundedRectangle(cornerRadius: Radius.container, style: .continuous)
        return VStack(alignment: .leading, spacing: Spacing.medium) { content() }
            .padding(Spacing.large)
            .frame(maxWidth: Self.maxWidth, alignment: .leading)
            .background(Fill.card, in: shape)
            .overlay {
                shape.strokeBorder(Tone.status("purple").opacity(ChipTint.strokeOpacity), lineWidth: Stroke.selection)
            }
            .frame(maxWidth: .infinity)
    }

    @ViewBuilder
    private func questions(_ name: String) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: Spacing.regular) {
                Circle()
                    .fill(Tone.status("purple"))
                    .frame(width: IconSize.stateDot, height: IconSize.stateDot)
                    .accessibilityHidden(true)
                Text(Copy.cardTitle(name)).font(.title3.weight(.bold))
            }
            small(Copy.cardCaption)
        }
        if !model.cardReviewDocs.isEmpty {
            VStack(alignment: .leading, spacing: Spacing.compact) {
                question(Copy.reviewsQuestion, Copy.reviewsQuestionCaption)
                WatchmanReviewRows(docs: model.cardReviewDocs, selection: { model.reviewChoice($0) },
                                   onPick: { model.pickReview($0, $1) })
                    .disabled(model.isSaving || model.isGone)
                if let hint = model.reviewHint { small(hint) }
            }
        }
        VStack(alignment: .leading, spacing: Spacing.compact) {
            question(Copy.mergeQuestion, Copy.mergeQuestionCaption)
            mergePicker.disabled(model.isSaving || model.isGone)
        }
        VStack(alignment: .leading, spacing: Spacing.compact) {
            question(Copy.goalQuestion, Copy.goalQuestionCaption)
            goalField
        }
        if let error = model.readError { failure(error) }
        if let error = model.settingsError { failure(error) }
        if let error = model.saveError { WatchmanErrorLine(text: error) }
        HStack(spacing: Spacing.medium) {
            Button(WatchmanSettingsCopy.save) { Task { await model.save() } }
                .buttonStyle(.kitPrimary)
                .disabled(!model.canSave)
            if model.isSaving { ProgressView().controlSize(.small) }
            if let hint = model.hint { small(hint) }
        }
    }

    /// The three segments; the menu where the pane is too narrow for them.
    private var mergePicker: some View {
        ViewThatFits(in: .horizontal) {
            mergeSegments
            WatchmanMergeMenu(choice: model.choice) { model.pick($0) }
        }
    }

    var mergeSegments: some View {
        KitSegmentedPicker(
            title: Copy.mergeQuestion,
            selection: Binding(get: { model.choice }, set: { if let choice = $0 { model.pick(choice) } }),
            segments: WatchmanMergeChoice.allCases.map { KitSegment(value: $0, title: Copy.choice($0)) }
        )
    }

    private var goalField: some View {
        TextEditor(text: Binding(get: { model.goalText }, set: { model.setGoal($0) }))
            .font(.callout)
            .scrollContentBackground(.hidden)
            .accessibilityLabel(Copy.goalQuestion)
            .frame(minHeight: ListLayout.lineMinHeight * 2)
            .fixedSize(horizontal: false, vertical: true)
            .overlay(alignment: .topLeading) {
                if model.goalText.isEmpty {
                    Text(Copy.goalPlaceholder)
                        .font(.callout)
                        .foregroundStyle(.tertiary)
                        .padding(.leading, Spacing.small)
                        .allowsHitTesting(false)
                        .accessibilityHidden(true)
                }
            }
            .padding(Spacing.compact)
            .background(Surface.text, in: RoundedRectangle(cornerRadius: Radius.control))
            .disabled(model.isSaving)
    }

    private func question(_ title: String, _ caption: String) -> some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(title).font(.callout.weight(.semibold))
            small(caption)
        }
    }

    private func failure(_ text: String) -> some View {
        HStack(spacing: Spacing.regular) {
            WatchmanErrorLine(text: text)
            Button(WatchmanSettingsCopy.retry) { Task { await model.load() } }
                .buttonStyle(.kitSecondary)
                .disabled(model.isLoading)
        }
    }

    private func small(_ text: String) -> some View {
        Text(text).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
    }
}

/// Who merges, as a menu pill. Picking the checked one is a pick too: it
/// gives a project on the default its own value.
struct WatchmanMergeMenu: View {
    let choice: WatchmanMergeChoice?
    let onPick: (WatchmanMergeChoice) -> Void

    private typealias Copy = WatchmanSetupCopy

    var body: some View {
        Menu {
            ForEach(WatchmanMergeChoice.allCases, id: \.self) { item in
                Toggle(Copy.choice(item), isOn: Binding(get: { choice == item }, set: { _ in onPick(item) }))
            }
        } label: {
            MenuLabel(text: choice.map(Copy.pill) ?? "—",
                      systemImage: "arrow.triangle.merge", color: Tone.status("gray"))
        }
        .menuStyle(.button)
        .buttonStyle(.plain)
        .menuIndicator(.hidden)
        .fixedSize()
        .accessibilityLabel(Copy.whoMerges)
        .accessibilityValue(choice.map(Copy.choice) ?? "")
    }
}
