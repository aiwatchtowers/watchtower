import SwiftUI

/// The first load still going behind the tabs (mockup frame 6): a thin strip under the Inbox's header. It is a
/// button back to the first-load screen.
struct FirstLoadStrip: View {
    static let loadingTitle = "Getting your data"
    static let gapTitle = "Some data is not loaded yet"

    @Environment(\.dynamicTypeSize) private var typeSize
    let progress: FirstLoadProgress
    let open: () -> Void

    var body: some View {
        Button(action: open) {
            VStack(spacing: Spacing.regular) {
                bar
                HStack(spacing: Spacing.regular) {
                    Text(title)
                    Spacer(minLength: 0)
                    if let percent {
                        Text("\(percent)%").monospacedDigit()
                    }
                }
                .font(TypeScale.meta)
                .foregroundStyle(.secondary)
            }
            // At these sizes the strip fills its height, and its bar would stand right under the header's text.
            .padding(.top, typeSize.isAccessibilitySize ? Spacing.regular : 0)
            .frame(minHeight: PhoneMetrics.minTouch)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel(title)
        .accessibilityValue(value)
    }

    private var title: String { progress.phase == .gap ? Self.gapTitle : Self.loadingTitle }

    /// A gap has no percent: what is left is not on its way just now.
    private var percent: Int? { progress.phase == .gap ? nil : progress.percent }

    /// Whether the bar moves with no count: only while the load goes on.
    private var isMoving: Bool { percent == nil && (progress.phase == .loading || progress.phase == .slow) }

    private var value: String {
        if let percent { return "\(percent)%" }
        return isMoving ? "Loading" : ""
    }

    @ViewBuilder
    private var bar: some View {
        if let percent {
            ThinProgressBar(value: Double(percent) / 100, tone: .accent)
        } else if isMoving {
            MovingBar()
        }
    }
}
