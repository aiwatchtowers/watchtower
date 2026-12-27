import DesignKit
import SwiftUI
import WatchtowerCore

/// The Filter window of the search in recordings: When, Person, Only. A press
/// takes effect at once.
struct RecordingFilterPopover: View {
    @Bindable var model: RecordingSearchModel
    @State private var typedName = ""

    private static let width: CGFloat = 330
    private static let suggestionLimit = 8

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            caption("When")
            whenPart
            caption("Person")
            personPart
            caption("Only")
            onlyPart
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.cozy)
        .frame(width: Self.width, alignment: .leading)
        .task { await model.loadPeople() }
    }

    private func caption(_ title: String) -> some View {
        Text(title)
            .font(.caption)
            .foregroundStyle(.secondary)
            .accessibilityAddTraits(.isHeader)
    }

    private func chip(
        _ title: String, isOn: Bool, maxTitleWidth: CGFloat? = nil, action: @escaping () -> Void
    ) -> some View {
        ToggleChip(title: title, state: isOn ? .on : .off, maxTitleWidth: maxTitleWidth, action: action)
            .accessibilityAddTraits(isOn ? .isSelected : [])
    }

    /// A long name or email is cut at the window's inner width; its help has it whole.
    private func personChip(_ name: String, isOn: Bool, action: @escaping () -> Void) -> some View {
        chip(name, isOn: isOn, maxTitleWidth: Self.width - 2 * (Spacing.medium + Spacing.regular), action: action)
            .help(isOn ? "Remove filter: \(name)" : name)
    }

    // MARK: - When

    private var pickedDay: Date? {
        if case .day(let day) = model.filters.when { day } else { nil }
    }

    @ViewBuilder private var whenPart: some View {
        FlowLayout(spacing: Spacing.compact) {
            chip("Any time", isOn: model.filters.when == .any) { model.filters.when = .any }
            chip("7 days", isOn: model.filters.when == .days7) { model.filters.when = .days7 }
            chip("30 days", isOn: model.filters.when == .days30) { model.filters.when = .days30 }
            chip("Pick a day…", isOn: pickedDay != nil) {
                if pickedDay == nil { model.filters.when = .day(Date()) }
            }
        }
        if let pickedDay {
            DatePicker(
                "Day",
                selection: Binding(get: { pickedDay }, set: { model.filters.when = .day($0) }),
                in: ...Date(),
                displayedComponents: [.date])
        }
    }

    // MARK: - Person

    @ViewBuilder private var personPart: some View {
        if let person = model.filters.person {
            personChip(person, isOn: true) { model.filters.person = nil }
        }
        switch model.people {
        case .notRead, .loading:
            HStack(spacing: Spacing.compact) {
                ProgressView().controlSize(.small)
                Text("Loading people…").font(.caption).foregroundStyle(.secondary)
            }
        case .failed:
            HStack(spacing: Spacing.regular) {
                Text("Couldn't load people").font(.caption).foregroundStyle(Tone.error)
                Button("Try again") { Task { await model.loadPeople() } }
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
            }
        case .names(let names):
            TextField("Name", text: $typedName)
                .textFieldStyle(.kit)
            let suggestions = Self.suggestions(names, typed: typedName, chosen: model.filters.person)
            if suggestions.isEmpty {
                Text(names.isEmpty ? "No people in the recordings yet" : "No other people match")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            } else {
                FlowLayout(spacing: Spacing.compact) {
                    ForEach(suggestions.prefix(Self.suggestionLimit), id: \.self) { name in
                        personChip(name, isOn: false) {
                            model.filters.person = name
                            typedName = ""
                        }
                    }
                }
            }
        }
    }

    /// The people whose name has the typed text, without the chosen one.
    static func suggestions(_ names: [String], typed: String, chosen: String?) -> [String] {
        let typed = typed.trimmingCharacters(in: .whitespaces)
        return names.filter { $0 != chosen && (typed.isEmpty || $0.localizedStandardContains(typed)) }
    }

    // MARK: - Only

    private var onlyPart: some View {
        FlowLayout(spacing: Spacing.compact) {
            ForEach(RecordingSearchFilters.Only.allCases, id: \.self) { only in
                chip(only.label, isOn: model.filters.only.contains(only)) {
                    model.filters.only.formSymmetricDifference([only])
                }
            }
        }
    }
}
