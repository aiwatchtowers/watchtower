import SwiftUI
import WatchtowerCore

/// The arm sheet's fields, for the focus.
enum WatchmanSheetField: Hashable {
    case goal, instruction
    case criterion(UUID)
}

/// The goal and its Done when list on the arm sheet (spec
/// 2026-12-09-watchman-mode §3): a criterion is added, dragged by its row to
/// another place and removed; Return in one goes to a new one.
struct WatchmanGoalFields: View {
    private typealias Copy = WatchmanArmingCopy

    @Bindable var model: WatchmanArmSheetModel
    let busy: Bool
    let focus: FocusState<WatchmanSheetField?>.Binding
    let onSubmit: () -> Void

    @State private var dropRow: UUID?

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            VStack(alignment: .leading, spacing: Spacing.small) {
                Text(Copy.goalLabel).font(.headline)
                TextField("", text: $model.goal, axis: .vertical)
                    .textFieldStyle(.kit)
                    .lineLimit(1...3)
                    .focused(focus, equals: .goal)
                    .onSubmit(onSubmit)
                    .accessibilityLabel(Copy.goalLabel)
                if let problem = model.goalProblem { caption(problem) }
            }
            VStack(alignment: .leading, spacing: Spacing.small) {
                HStack(spacing: Spacing.regular) {
                    Text(Copy.criteriaLabel).font(.headline)
                    if model.draft == .running {
                        ProgressView().controlSize(.mini)
                        Text(Copy.drafting).font(.caption).foregroundStyle(.secondary)
                    }
                }
                if model.draft == .failed { caption(Copy.draftFailed) }
                if model.criteria.count > WatchmanArmSheet.visibleRows {
                    // The buttons stay on screen.
                    ScrollView { rows }.frame(height: Self.listHeight)
                } else {
                    rows
                }
                if let problem = model.criteriaProblem { caption(problem) }
                Button(action: add) { Label(Copy.addCriterion, systemImage: "plus") }
                    .buttonStyle(.kitQuiet)
                    .disabled(!model.canAdd)
            }
        }
        .disabled(busy)
    }

    private static let listHeight = CGFloat(WatchmanArmSheet.visibleRows) * (ListLayout.lineMinHeight + Spacing.small)

    private var rows: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            ForEach(model.criteria) { row($0) }
        }
    }

    private func row(_ criterion: WatchmanArmSheetModel.Criterion) -> some View {
        let id = criterion.id
        return HStack(spacing: Spacing.small) {
            handle(criterion)
            textField(criterion)
            Button { model.removeCriterion(id) } label: { Image(systemName: "xmark") }
                .buttonStyle(.kitIcon(isOn: false))
                .help(Copy.removeCriterion)
                .accessibilityLabel(Copy.removeCriterion)
        }
        .background(dropRow == id ? Fill.selected : Color.clear, in: RoundedRectangle(cornerRadius: Radius.row))
        .dropDestination(for: String.self) { payloads, _ in
            drop(payloads, on: id)
        } isTargeted: { over in
            if over { dropRow = id } else if dropRow == id { dropRow = nil }
        }
    }

    private func handle(_ criterion: WatchmanArmSheetModel.Criterion) -> some View {
        Image(systemName: "line.3.horizontal")
            .foregroundStyle(.tertiary)
            .frame(width: IconSize.composer)
            .contentShape(Rectangle())
            .draggable(criterion.id.uuidString) { Text(criterion.text).font(.callout).lineLimit(1) }
            .help("Drag to reorder")
            .accessibilityLabel("Reorder")
            .accessibilityAction(named: "Move up") { move(criterion.id, by: -1) }
            .accessibilityAction(named: "Move down") { move(criterion.id, by: 1) }
    }

    private func textField(_ criterion: WatchmanArmSheetModel.Criterion) -> some View {
        let text = Binding<String>(get: { criterion.text }, set: { model.setCriterion(criterion.id, $0) })
        return TextField(Copy.criterionPlaceholder, text: text, axis: .vertical)
            .textFieldStyle(.kit)
            .lineLimit(1...3)
            .focused(focus, equals: .criterion(criterion.id))
            .onSubmit(add)
    }

    private func drop(_ payloads: [String], on id: UUID) -> Bool {
        guard let dragged = payloads.first.flatMap({ UUID(uuidString: $0) }) else { return false }
        model.moveCriterion(dragged, to: id)
        return true
    }

    private func add() {
        if let id = model.addCriterion() { focus.wrappedValue = .criterion(id) }
    }

    private func move(_ id: UUID, by step: Int) {
        guard let index = model.criteria.firstIndex(where: { $0.id == id }),
              model.criteria.indices.contains(index + step) else { return }
        model.moveCriterion(id, to: model.criteria[index + step].id)
    }

    private func caption(_ text: String) -> some View {
        Text(text).font(.caption).foregroundStyle(Tone.warning).fixedSize(horizontal: false, vertical: true)
    }
}

/// Who merges on the project: asked by the hand-over that finds it never
/// set, a line with a way to Project settings otherwise.
struct WatchmanMergingRow: View {
    private typealias Copy = WatchmanArmingCopy

    @Bindable var model: WatchmanArmSheetModel
    let busy: Bool
    let onProjectSettings: (() -> Void)?

    var body: some View {
        if model.merging != .none {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                Image(systemName: Copy.mergingIcon).foregroundStyle(.secondary).frame(width: IconSize.composer)
                VStack(alignment: .leading, spacing: Spacing.small) { content }
            }
        }
    }

    @ViewBuilder private var content: some View {
        switch model.merging {
        case .none:
            EmptyView()
        case .ask:
            Text(Copy.mergingQuestion).font(.callout.weight(.semibold))
            Picker(Copy.mergingQuestion, selection: $model.mergePick) {
                ForEach([WatchmanMergeChoice.off, .umbrella, .all], id: \.self) { Text(Copy.mergingChoice($0)).tag($0) }
            }
            .pickerStyle(.radioGroup)
            .labelsHidden()
            .disabled(busy)
        case let .fixed(choice):
            Text(Copy.mergingLine(choice)).font(.callout).fixedSize(horizontal: false, vertical: true)
            link
        case let .unread(error):
            Text(Copy.mergingUnread(error)).font(.callout).fixedSize(horizontal: false, vertical: true)
            link
        }
    }

    @ViewBuilder private var link: some View {
        if let onProjectSettings {
            Button(action: onProjectSettings) {
                HStack(spacing: Spacing.tight) {
                    Text(Copy.projectSettings)
                    Image(systemName: "chevron.right")
                }
            }
            .buttonStyle(.kitQuiet)
            .disabled(busy)
        }
    }
}
