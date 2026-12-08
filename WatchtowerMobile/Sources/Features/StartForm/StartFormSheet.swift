import SwiftUI
import WatchtowerKit

/// An automation's start form (#2683, mockup "iPhone — sheet"): Cancel, the
/// automation's name and Run in the bar, one row per field — a select as a
/// navigation picker, a number with a stepper — and the footer. The same
/// sheet serves the workbench's Automations and the Inbox card's Run Now; for
/// a `confirm: true` recipe it is the confirmation. Run hands the values to
/// `run` and closes; Cancel sends nothing.
struct StartFormSheet: View {
    @Bindable var model: StartFormSheetModel
    let host: TowerHost
    let run: (StartFormSheetModel) -> Void
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            Form {
                ForEach(model.fields) { field in
                    Section {
                        row(field)
                    } header: {
                        if field.type == .textarea || field.type == .text { Text(field.label) }
                    } footer: {
                        if let message = model.fieldErrors[field.key] {
                            Text(message).foregroundStyle(.red)
                        }
                    }
                }
                Section {
                    EmptyView()
                } footer: {
                    VStack(alignment: .leading, spacing: Spacing.tight) {
                        if let blocking = model.blockingMessage, model.fieldErrors.isEmpty {
                            Text(blocking)
                        }
                        Text(StartFormText.footer(host))
                    }
                }
            }
            .navigationTitle(model.name)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(StartFormText.cancel) { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button(StartFormText.run) {
                        run(model)
                        dismiss()
                    }
                    .fontWeight(.semibold)
                    .disabled(!model.canRun)
                }
            }
        }
    }

    @ViewBuilder
    private func row(_ field: StartFormField) -> some View {
        switch field.type {
        case .text:
            TextField(field.label, text: textBinding(field.key))
                .accessibilityLabel(title(field))
        case .textarea:
            TextField(field.label, text: textBinding(field.key), axis: .vertical)
                .lineLimit(3...8)
                .accessibilityLabel(title(field))
        case .select:
            Picker(title(field), selection: textBinding(field.key)) {
                if field.defaultValue == nil { Text(StartFormText.choose).tag("") }
                ForEach(field.options, id: \.self) { Text($0).tag($0) }
            }
            .pickerStyle(.navigationLink)
        case .toggle:
            Toggle(title(field), isOn: Binding(get: { model.toggle(field.key) }, set: { model.setToggle($0, for: field.key) }))
        case .number:
            HStack {
                Text(title(field))
                Spacer(minLength: Spacing.regular)
                TextField("", text: Binding(get: { model.numberText[field.key] ?? "" }, set: { model.setNumberText($0, for: field.key) }))
                    .keyboardType(.decimalPad)
                    .multilineTextAlignment(.trailing)
                    .foregroundStyle(.secondary)
                    .accessibilityLabel(title(field))
                Stepper(title(field)) {
                    model.step(field.key, by: 1)
                } onDecrement: {
                    model.step(field.key, by: -1)
                }
                .labelsHidden()
            }
        }
    }

    /// "Project *" for a required field.
    private func title(_ field: StartFormField) -> String {
        field.required ? field.label + " *" : field.label
    }

    private func textBinding(_ key: String) -> Binding<String> {
        Binding(get: { model.text(key) }, set: { model.setText($0, for: key) })
    }
}
