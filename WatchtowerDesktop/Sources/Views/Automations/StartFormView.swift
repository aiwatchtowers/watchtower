import ChatUI
import SwiftUI
import WatchtowerCore

/// An automation's start form (spec §3.1, mockup
/// `docs/design/mockups/automation-start-form`): the name and the
/// description's lead, one row per field, the CLI's refusal and the
/// "Finish this form first" notice above the buttons, **Cancel** (Esc) and
/// **Run** (↩; ⌘↩ inside a textarea). It lives in `AutomationStartFormPanel`,
/// a floating panel over any app (style-guide exception D13(a)).
struct StartFormView: View {
    @Bindable var model: StartFormModel
    /// The fields' tallest height: past it they scroll, and the header and
    /// the buttons stay in view (the panel never outgrows its screen).
    var maxFieldsHeight: CGFloat = .infinity
    let run: () -> Void
    let cancel: () -> Void

    @FocusState private var focus: String?

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            header
            // The fields and a refusal scroll together; header, notice and
            // buttons stay in view on any screen.
            ScrollViewReader { proxy in
                ScrollView {
                    VStack(alignment: .leading, spacing: Spacing.medium) {
                        VStack(alignment: .leading, spacing: Spacing.medium) {
                            ForEach(model.subject.inputs, id: \.key) { field in
                                row(field)
                            }
                        }
                        .disabled(model.isSubmitting)
                        if let error = model.inlineError {
                            Text(error)
                                .font(.caption)
                                .foregroundStyle(Tone.error)
                                .fixedSize(horizontal: false, vertical: true)
                                .id(Self.errorID)
                        }
                    }
                    .padding(Stroke.selection) // room for the focus ring
                }
                // Each refusal (the same text again included) bumps the token.
                .onChange(of: model.refusals) {
                    guard let target = Self.scrollTarget(inlineError: model.inlineError) else { return }
                    withAnimation { proxy.scrollTo(target, anchor: .bottom) }
                }
            }
            .scrollBounceBehavior(.basedOnSize)
            .frame(maxHeight: maxFieldsHeight)
            .fixedSize(horizontal: false, vertical: true)
            if let notice = model.notice {
                Text(notice)
                    .font(.caption.weight(.medium))
                    .foregroundStyle(Tone.warning)
            }
            footer
        }
        .padding(Spacing.page)
        .frame(width: PaneWidth.narrowPage)
        .background(Surface.window)
        .onAppear { focus = Self.firstFocus(model.subject.inputs) }
    }

    private var header: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: Spacing.regular) {
                Image(systemName: "bolt.fill")
                    .foregroundStyle(Color.accentColor)
                    .accessibilityHidden(true)
                Text(model.subject.name)
                    .font(.headline)
                    .lineLimit(2)
            }
            if !model.subject.lead.isEmpty {
                Text(model.subject.lead)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .lineLimit(3)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    @ViewBuilder
    private func row(_ field: StartFormField) -> some View {
        if field.type == .toggle {
            // The label on the left, the switch at the row's end (the mockup).
            HStack(spacing: Spacing.regular) {
                Text(field.label).font(.body.weight(.medium))
                Spacer(minLength: Spacing.regular)
                Toggle(field.label, isOn: Binding(
                    get: { if case let .bool(on)? = model.values[field.key] { on } else { false } },
                    set: { model.setToggle($0, for: field.key) }
                ))
                .labelsHidden()
                .toggleStyle(.switch)
                .controlSize(.small)
            }
        } else {
            VStack(alignment: .leading, spacing: Spacing.small) {
                label(field)
                control(field)
                if let message = model.fieldErrors[field.key] {
                    Text(message)
                        .font(.caption)
                        .foregroundStyle(Tone.error)
                }
            }
        }
    }

    private func label(_ field: StartFormField) -> some View {
        HStack(spacing: Spacing.tight) {
            Text(field.label).font(.body.weight(.medium))
            if field.required {
                Text("*")
                    .foregroundStyle(Tone.error)
                    .accessibilityLabel("required")
            }
        }
    }

    @ViewBuilder
    private func control(_ field: StartFormField) -> some View {
        switch field.type {
        case .select:
            Picker(field.label, selection: textBinding(field)) {
                if !field.required || text(field).isEmpty {
                    Text("Choose…").tag("")
                }
                ForEach(field.options, id: \.self) { option in
                    Text(option).tag(option)
                }
            }
            .labelsHidden()
            .accessibilityLabel(field.label)
        case .textarea:
            TextEditor(text: textBinding(field))
                .font(.body)
                .scrollContentBackground(.hidden)
                .focused($focus, equals: field.key)
                .padding(Spacing.small)
                .frame(minHeight: Self.textareaHeight, maxHeight: Self.textareaHeight * 2)
                .background(Surface.text, in: RoundedRectangle(cornerRadius: Radius.control, style: .continuous))
                .overlay {
                    RoundedRectangle(cornerRadius: Radius.control, style: .continuous)
                        .strokeBorder(focus == field.key ? Color.accentColor : Stroke.hairlineColor,
                                      lineWidth: focus == field.key ? Stroke.selection : Stroke.hairline)
                }
                .accessibilityLabel(field.label)
        case .number:
            HStack(spacing: Spacing.regular) {
                TextField(field.label, text: Binding(
                    get: { model.numberText[field.key] ?? "" },
                    set: { model.setNumberText($0, for: field.key) }
                ), prompt: Text(""))
                .textFieldStyle(.kit)
                .monospacedDigit()
                .frame(width: ListLayout.numberColumn)
                .focused($focus, equals: field.key)
                if let hint = Self.rangeHint(field) {
                    Text(hint)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .monospacedDigit()
                }
            }
        case .text, .toggle:
            TextField(field.label, text: textBinding(field), prompt: Text(""))
                .textFieldStyle(.kit)
                .focused($focus, equals: field.key)
        }
    }

    private var footer: some View {
        HStack(spacing: Spacing.regular) {
            Text(Self.hint(rerunOf: model.rerunOf, submitting: model.isSubmitting))
                .font(.caption)
                .foregroundStyle(.secondary)
            Spacer(minLength: Spacing.regular)
            if model.isSubmitting {
                ProgressView().controlSize(.small)
            }
            Button("Cancel", action: cancel)
                .buttonStyle(.kitSecondary)
                .keyboardShortcut(.cancelAction)
                .disabled(model.isSubmitting)
            Button { ComposedText.commit(then: run) } label: {
                Text("Run ↩")
            }
            .buttonStyle(.kitPrimary)
            .keyboardShortcut(.defaultAction)
            .disabled(!model.canRun)
            .accessibilityLabel("Run")
        }
        // ⌘↩ runs from inside a textarea, where ↩ is a new line.
        .background {
            Button("Run") { ComposedText.commit(then: run) }
                .keyboardShortcut(.return, modifiers: .command)
                .disabled(!model.canRun)
                .opacity(0)
                .accessibilityHidden(true)
        }
    }

    private func text(_ field: StartFormField) -> String {
        if case let .string(text)? = model.values[field.key] { text } else { "" }
    }

    private func textBinding(_ field: StartFormField) -> Binding<String> {
        Binding(get: { text(field) }, set: { model.setText($0, for: field.key) })
    }

    // MARK: - Words

    /// A textarea's height at rest: about three lines.
    static let textareaHeight: CGFloat = 64

    /// The field that takes the keyboard first: the first one to type in
    /// (a select is a menu, a toggle a switch).
    static func firstFocus(_ fields: [StartFormField]) -> String? {
        fields.first { [.text, .textarea, .number].contains($0.type) }?.key
    }

    /// The footer's hint: which run prefilled the form (D8), and how to
    /// leave — not while Run is on its way, when Esc does nothing.
    static func hint(rerunOf: Int64?, submitting: Bool = false) -> String {
        let rerun = rerunOf.map { "Rerun: values from run #\($0)" }
        return [rerun, submitting ? nil : "Esc cancels"].compactMap(\.self).joined(separator: " · ")
    }

    /// The refusal's row in the scroll area.
    static let errorID = "start-form-refusal"

    /// Where the scroll area goes when the inline error changes: a refusal
    /// below the fold scrolls into view; a cleared one moves nothing.
    static func scrollTarget(inlineError: String?) -> String? {
        inlineError == nil ? nil : errorID
    }

    /// The panel's header, footer and padding around the fields, kept in
    /// view on any screen; the fields get the rest and scroll past it.
    static let chromeHeight: CGFloat = 200

    /// The fields' tallest height on a screen whose visible part is
    /// `screenHeight` tall (unknown: no cap); never below two textareas.
    static func maxFieldsHeight(screenHeight: CGFloat?) -> CGFloat {
        guard let screenHeight else { return .infinity }
        return max(screenHeight - chromeHeight, textareaHeight * 2)
    }

    /// A number field's bounds beside it: "1–90", "at least 2", "at most 90".
    static func rangeHint(_ field: StartFormField) -> String? {
        switch (field.min, field.max) {
        case let (min?, max?): "\(StartFormValue.goNumberText(min))–\(StartFormValue.goNumberText(max))"
        case let (min?, nil): "at least \(StartFormValue.goNumberText(min))"
        case let (nil, max?): "at most \(StartFormValue.goNumberText(max))"
        case (nil, nil): nil
        }
    }
}
