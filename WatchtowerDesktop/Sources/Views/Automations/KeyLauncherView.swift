import SwiftUI
import WatchtowerCore

/// A key as a small keycap ("⌥Space", "d"); `lit` fills it with the accent
/// (the typed part of a launcher row's sequence).
struct KeyCap: View {
    let text: String
    var lit = false

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: Radius.mark, style: .continuous)
        Text(text)
            .font(.caption.monospaced().weight(.medium))
            .foregroundStyle(lit ? AnyShapeStyle(.white) : AnyShapeStyle(.primary))
            .padding(.horizontal, Spacing.small)
            .padding(.vertical, Spacing.tight)
            .background(lit ? AnyShapeStyle(Color.accentColor) : AnyShapeStyle(Fill.card), in: shape)
            .overlay(shape.strokeBorder(lit ? AnyShapeStyle(Color.accentColor) : AnyShapeStyle(.tertiary),
                                        lineWidth: Stroke.hairline))
    }
}

/// A sequence as keycaps, the first `lit` of them lit.
struct KeyCaps: View {
    let keys: String
    var lit = 0

    var body: some View {
        HStack(spacing: Spacing.tight) {
            ForEach(Array(keys.enumerated()), id: \.offset) { index, key in
                KeyCap(text: String(key), lit: index < lit)
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(keys.map(String.init).joined(separator: " "))
    }
}

/// The key launcher (spec §3.2, D13(b)): the leader and the typed keys,
/// then every bound automation sorted by sequence — the matching rows with
/// their typed keys lit, the rest dimmed. Keys reach `model` through the
/// panel (`KeyLauncherPanelController`); a click on a row activates it.
struct KeyLauncherView: View {
    static let width: CGFloat = 560
    static let emptyText = "No key sequences yet — set Keys on an automation's card"

    let model: KeyLauncherModel
    let leader: KeyCombo
    let onActivate: (QuickRunRow) -> Void
    let onOpenAutomations: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            field
                .modifier(ShakeEffect(shakes: CGFloat(model.shakes)))
                .animation(.linear(duration: 0.3), value: model.shakes)
            Divider()
            if let error = model.loadError {
                failed(error)
            } else if model.visible.isEmpty {
                empty
            } else {
                rows
            }
        }
        .frame(width: Self.width)
        .background(Surface.window, in: RoundedRectangle(cornerRadius: Radius.container, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Automation keys")
    }

    private var field: some View {
        HStack(spacing: Spacing.regular) {
            KeyCap(text: leader.display)
            Text(model.typed.map(String.init).joined(separator: " "))
                .font(.title3.monospaced().weight(.semibold))
            + Text("▏").font(.title3).foregroundColor(.accentColor)
            Spacer(minLength: Spacing.regular)
            Text("type keys · ↑↓ ↩ · esc")
                .font(.caption)
                .foregroundStyle(.tertiary)
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.medium)
    }

    private var rows: some View {
        ScrollViewReader { proxy in
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    ForEach(model.visible) { row in
                        rowView(row).id(row.id)
                    }
                }
                .padding(Spacing.compact)
            }
            .frame(maxHeight: 360)
            .fixedSize(horizontal: false, vertical: true)
            // ↑↓ and typed keys keep the picked row in view, like the Run Automation palette.
            .onChange(of: model.selection) { _, id in
                if let id { proxy.scrollTo(id) }
            }
        }
    }

    private func rowView(_ row: KeyLauncherRow) -> some View {
        let lit: Int
        let dimmed: Bool
        switch model.state(of: row) {
        case let .match(count): (lit, dimmed) = (count, false)
        case .dimmed: (lit, dimmed) = (0, true)
        }
        let unavailable = row.row.reason != nil
        return HStack(spacing: Spacing.medium) {
            KeyCaps(keys: row.sequence, lit: lit)
                .frame(width: ListLayout.markColumn * 3, alignment: .leading)
            Text(row.row.name)
                .font(.body.weight(.medium))
                .foregroundStyle(unavailable ? .secondary : .primary)
                .lineLimit(1)
            Spacer(minLength: Spacing.regular)
            Text(row.detail)
                .font(.caption)
                .foregroundStyle(.secondary)
                .lineLimit(1)
        }
        .kitRow(isSelected: model.selection == row.id)
        .opacity(dimmed ? 0.38 : 1)
        .onTapGesture { onActivate(row.row) }
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(.isButton)
    }

    /// The rows could not be read: the reason, never "No key sequences yet" or the last rows.
    private func failed(_ error: String) -> some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(error)
                .font(.callout)
                .foregroundStyle(Tone.warning)
            Button("Open Automations", action: onOpenAutomations)
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
        .padding(Spacing.large)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var empty: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text(Self.emptyText)
                .font(.callout)
                .foregroundStyle(.secondary)
            Button("Open Automations", action: onOpenAutomations)
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
        .padding(Spacing.large)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// A short side-to-side shake each time `shakes` grows (a key that matches nothing).
private struct ShakeEffect: GeometryEffect {
    var shakes: CGFloat

    var animatableData: CGFloat {
        get { shakes }
        set { shakes = newValue }
    }

    func effectValue(size: CGSize) -> ProjectionTransform {
        ProjectionTransform(CGAffineTransform(translationX: Spacing.compact * sin(shakes * .pi * 4), y: 0))
    }
}
