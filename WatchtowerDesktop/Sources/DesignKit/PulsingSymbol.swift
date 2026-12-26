import AppKit
import SwiftUI

/// An SF Symbol that fades in and out while `isActive` — a running agent's
/// dot, the live line's glyph. The fade is a Core Animation on the symbol's
/// own layer, so the render server draws it and the app does no work. Use it
/// instead of `.symbolEffect(.pulse)`, which lays out the whole window on the
/// main thread on every frame for as long as it runs.
///
/// Reduce Motion keeps it still. It is no accessibility element: a caller whose
/// symbol carries meaning makes its own (`.accessibilityElement(children:
/// .ignore)` and a label).
public struct PulsingSymbol: View {
    private let systemName: String
    private let font: Font
    private let color: Color
    private let isActive: Bool
    @Environment(\.accessibilityReduceMotion) private var systemReduceMotion
    @Environment(\.pulseReduceMotion) private var reduceMotionOverride

    public init(_ systemName: String, font: Font, color: Color, isActive: Bool) {
        self.systemName = systemName
        self.font = font
        self.color = color
        self.isActive = isActive
    }

    public var body: some View {
        let pulses = isActive && !(reduceMotionOverride ?? systemReduceMotion)
        // The still image keeps the place in both states, so nothing moves
        // when the pulse starts or stops. It is hidden under the pulse: a dim
        // copy there would darken a translucent colour.
        image
            .opacity(pulses ? 0 : 1)
            .overlay { if pulses { PulsingLayer(content: image) } }
            .accessibilityHidden(true)
    }

    private var image: PulsingSymbolImage { PulsingSymbolImage(systemName: systemName, font: font, color: color) }
}

extension EnvironmentValues {
    /// Wins over the system's Reduce Motion for the pulsing symbols inside:
    /// `true` keeps them still where a layer is not drawn (a drag preview),
    /// `false` lets a test see them pulse on any Mac.
    @Entry package var pulseReduceMotion: Bool? // swiftlint:disable:this discouraged_optional_boolean
}

/// The one drawing of the symbol, still or on the pulsing layer. Its font and
/// colour are its own: the pulsing copy does not inherit the caller's.
struct PulsingSymbolImage: View {
    let systemName: String
    let font: Font
    let color: Color

    var body: some View {
        Image(systemName: systemName).font(font).foregroundStyle(color)
    }
}

private struct PulsingLayer: NSViewRepresentable {
    let content: PulsingSymbolImage

    func makeNSView(context: Context) -> PulsingSymbolView { PulsingSymbolView(rootView: content) }

    func updateNSView(_ view: PulsingSymbolView, context: Context) { view.rootView = content }
}

final class PulsingSymbolView: NSHostingView<PulsingSymbolImage> {
    static let animationKey = "pulse"

    required init(rootView: PulsingSymbolImage) {
        super.init(rootView: rootView)
        // The still image under it sets the size.
        sizingOptions = []
        safeAreaRegions = []
        wantsLayer = true
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    /// Core Animation may drop a layer's animations while it is in no window.
    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        guard window != nil, let layer, layer.animation(forKey: Self.animationKey) == nil else { return }
        let pulse = CABasicAnimation(keyPath: "opacity")
        pulse.fromValue = 1
        pulse.toValue = 0.35
        pulse.duration = 0.9
        pulse.autoreverses = true
        pulse.repeatCount = .infinity
        pulse.timingFunction = CAMediaTimingFunction(name: .easeInEaseOut)
        pulse.isRemovedOnCompletion = false
        layer.add(pulse, forKey: Self.animationKey)
    }

    /// Clicks belong to the row or button around the symbol.
    override func hitTest(_ point: NSPoint) -> NSView? { nil }
}
