import SwiftUI
import WatchtowerKit
import WatchtowerSync

/// The first-run card over the Watchman feed (watchman-settings mockup 4, watchman-checkpoints mockup 5): who approves
/// the documents the project has not stored, who merges and an optional goal, saved together. It draws nothing once
/// the project has its own merge choice, and before the first record.
struct WatchmanSetupCardView: View {
    let model: WatchmanSettingsModel
    let workbenchName: String

    var body: some View {
        if model.needsSetup {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                HStack(spacing: Spacing.compact) {
                    Circle().fill(PhoneTone.purple.color).frame(width: 8, height: 8).accessibilityHidden(true)
                    Text(WatchmanSettingsText.title(workbenchName, asksReviews: !model.cardReviewDocs.isEmpty))
                        .font(TypeScale.rowEmphasis).accessibilityAddTraits(.isHeader)
                }
                if !model.cardReviewDocs.isEmpty {
                    WatchmanSectionLabel(text: WatchmanText.reviewsQuestion)
                    WatchmanCaption(text: WatchmanText.reviewsCardCaption)
                    WatchmanReviewRows(docs: model.cardReviewDocs, selection: model.reviewChoice, isEnabled: model.canEdit) {
                        model.pickReview($0, $1)
                    }
                    if let hint = model.reviewHint { WatchmanCaption(text: hint) }
                }
                WatchmanMergePicker(selection: model.choice, isEnabled: model.canEdit) { model.pick($0) }
                if let hint = model.armedHint {
                    Text(hint).font(TypeScale.meta).foregroundStyle(.secondary)
                }
                WatchmanGoalField(model: model, isOptional: true)
                WatchmanSaveStatus(model: model)
                HStack {
                    Spacer()
                    Button(WatchmanSettingsText.save) { model.save() }
                        .buttonStyle(.borderedProminent)
                        .disabled(!model.canEdit)
                }
            }
            .card(.watchman)
            .onDisappear { model.forgetSeenFailure() }
        }
    }
}

enum WatchmanSettingsText {
    static let sectionTitle = "Project setup"
    static let whoMerges = "Who merges?"
    static let progressReport = "Progress report"
    static let progressReportCaption =
        "While a goal is handed over, Watchman checks the plan and writes a short report in the goal chat."
    static let goal = "Goal"
    static let optional = "Optional"
    static let goalPlaceholder = "e.g. Never touch billing…"
    static let limits = "Limits, all projects"
    static let learning = "Learning"
    static let save = "Save"

    static func title(_ workbench: String, asksReviews: Bool) -> String {
        "\(asksReviews ? "Three" : "Two") things for \(workbench)"
    }

    static func segment(_ value: WatchmanAutoMerge) -> String {
        switch value {
        case .off: "Me"
        case .umbrella: "Tasks: Watchman"
        case .all: "All: Watchman"
        }
    }

    /// The Progress report menu's items, as the Mac's.
    static func checkin(_ value: WatchmanCheckinEvery) -> String {
        switch value {
        case .off: "Off"
        case .every1h: "Every hour"
        default: "Every \(value.rawValue.dropLast()) h"
        }
    }
}

struct WatchmanSectionLabel: View {
    let text: String

    var body: some View {
        Text(text).font(TypeScale.sectionHeader).accessibilityAddTraits(.isHeader)
    }
}

struct WatchmanCaption: View {
    let text: String

    var body: some View {
        Text(text).font(TypeScale.meta).foregroundStyle(.secondary)
    }
}

struct WatchmanMergePicker: View {
    let selection: WatchmanAutoMerge?
    let isEnabled: Bool
    let select: (WatchmanAutoMerge) -> Void
    @State private var taps = 0

    var body: some View {
        WatchmanSectionLabel(text: WatchmanSettingsText.whoMerges)
        WatchmanSegments(
            values: WatchmanAutoMerge.allCases, title: WatchmanSettingsText.segment, label: WatchmanSettingsText.whoMerges,
            selection: selection, taps: taps
        ) { value in
            taps += 1
            select(value)
        }
        .disabled(!isEnabled)
    }
}

/// How often Watchman reports on a handed-over goal, as a menu picker over its caption.
struct WatchmanCheckinPicker: View {
    let selection: WatchmanCheckinEvery
    let isEnabled: Bool
    let select: (WatchmanCheckinEvery) -> Void

    var body: some View {
        WatchmanSectionLabel(text: WatchmanSettingsText.progressReport)
        Picker(WatchmanSettingsText.progressReport, selection: Binding(get: { selection }, set: select)) {
            ForEach(WatchmanCheckinEvery.allCases, id: \.self) { Text(WatchmanSettingsText.checkin($0)).tag($0) }
        }
        .pickerStyle(.menu)
        .disabled(!isEnabled)
        WatchmanCaption(text: WatchmanSettingsText.progressReportCaption)
    }
}

/// Segments as a UIKit control: SwiftUI's segmented picker makes them equally wide, which cuts "Tasks: Watchman" on
/// every iPhone. Here each is as wide as its text needs.
struct WatchmanSegments<Value: Hashable>: UIViewRepresentable {
    let values: [Value]
    let title: (Value) -> String
    let label: String
    let selection: Value?
    /// Changes with every tap, so each one ends in `updateUIView`. UIKit moves the segment itself, and a save that
    /// fails before the next render leaves `selection` as it was: without this the control would keep the failed pick.
    let taps: Int
    let select: (Value) -> Void

    func makeCoordinator() -> Coordinator { Coordinator(values: values) }

    func makeUIView(context: Context) -> UISegmentedControl {
        let control = UISegmentedControl(items: values.map(title))
        control.apportionsSegmentWidthsByContent = true
        control.accessibilityLabel = label
        control.addTarget(context.coordinator, action: #selector(Coordinator.changed(_:)), for: .valueChanged)
        return control
    }

    func updateUIView(_ control: UISegmentedControl, context: Context) {
        context.coordinator.select = select
        control.isEnabled = context.environment.isEnabled
        control.selectedSegmentIndex = selection.flatMap { values.firstIndex(of: $0) } ?? UISegmentedControl.noSegment
    }

    func sizeThatFits(_ proposal: ProposedViewSize, uiView: UISegmentedControl, context: Context) -> CGSize? {
        let fitting = uiView.intrinsicContentSize
        guard let width = proposal.width, width.isFinite else { return fitting }
        return CGSize(width: width, height: fitting.height)
    }

    @MainActor
    final class Coordinator: NSObject {
        let values: [Value]
        var select: (Value) -> Void = { _ in }

        init(values: [Value]) { self.values = values }

        @objc func changed(_ control: UISegmentedControl) {
            guard values.indices.contains(control.selectedSegmentIndex) else { return }
            select(values[control.selectedSegmentIndex])
        }
    }
}

/// The goal as a growing field. Return ends the edit: a goal is one paragraph on the phone. `submit` runs on Return,
/// `leave` when the owner leaves the field.
struct WatchmanGoalField: View {
    let model: WatchmanSettingsModel
    var isOptional = false
    var submit: () -> Void = {}
    var leave: () -> Void = {}
    @FocusState private var isFocused: Bool

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.small) {
            WatchmanSectionLabel(text: WatchmanSettingsText.goal)
            if isOptional {
                Text(WatchmanSettingsText.optional).font(TypeScale.meta).foregroundStyle(.secondary)
            }
        }
        TextField(WatchmanSettingsText.goalPlaceholder, text: Binding(get: { model.goal }, set: edit), axis: .vertical)
            .font(.subheadline)
            .lineLimit(2...6)
            .submitLabel(.done)
            .focused($isFocused)
            .disabled(!model.canEdit)
            .accessibilityLabel(WatchmanSettingsText.goal)
            .watchmanWell()
            .onChange(of: isFocused) { _, focused in
                if !focused { leave() }
            }
            .onDisappear {
                if isFocused { leave() }
            }
    }

    private func edit(_ text: String) {
        if Self.isReturn(from: model.goal, to: text) {
            submit()
            isFocused = false
        } else {
            model.editGoal(text)
        }
    }

    /// One typed line break, not a pasted text or a goal written with several lines.
    static func isReturn(from old: String, to new: String) -> Bool {
        new.count == old.count + 1 && new.filter(\.isNewline).count == old.filter(\.isNewline).count + 1
    }
}

/// A save on its way, or why the last one did not land.
struct WatchmanSaveStatus: View {
    @Environment(AppEnvironment.self) private var env
    let model: WatchmanSettingsModel

    var body: some View {
        if model.isSaving {
            HStack(spacing: Spacing.compact) {
                ProgressView().controlSize(.small)
                // The heartbeat goes stale with the clock alone.
                TimelineView(.periodic(from: .now, by: 30)) { context in
                    Text(Self.caption(heartbeat: env.workbenchReplica.snapshot.heartbeat, now: context.date))
                        .font(TypeScale.meta).foregroundStyle(.secondary)
                }
            }
        } else if let problem = model.problem {
            Text(problem).font(.footnote).foregroundStyle(.red).textSelection(.enabled)
        }
    }

    static func caption(heartbeat: HeartbeatPayload?, now: Date) -> String {
        MacStatus(heartbeat: heartbeat, now: now).isOnline ? BoardWriteText.sending : BoardWriteText.waitingForMac
    }
}

extension View {
    /// The setup's text well: the goal, the limits, the learning line.
    func watchmanWell() -> some View {
        padding(Spacing.regular)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Color(.systemBackground), in: RoundedRectangle(cornerRadius: Radius.row, style: .continuous))
            .overlay(RoundedRectangle(cornerRadius: Radius.row, style: .continuous)
                .strokeBorder(Stroke.hairlineColor, lineWidth: Stroke.hairline))
    }
}
