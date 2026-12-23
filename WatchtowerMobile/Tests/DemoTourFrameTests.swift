import SwiftUI
import UIKit
import XCTest
@testable import WatchtowerMobile

/// The demo tour's banner sits above the tabs, never under a pushed screen's navigation bar (#3353: on a device the
/// chat's back button lay under the banner, its title over the banner's text, and the back button took no taps).
@MainActor
final class DemoTourFrameTests: XCTestCase {
    private struct Tabs: View {
        @Binding var path: [Int]
        var body: some View {
            TabView {
                NavigationStack(path: $path) {
                    Text("root")
                        .navigationTitle("Chats")
                        .navigationDestination(for: Int.self) { Text("chat \($0)").navigationTitle("Chat \($0)") }
                }
                .tabItem { Text("Chats") }
            }
        }
    }

    private struct Host: View {
        @State var path: [Int] = []
        let pushed: Bool
        var body: some View {
            DemoTourFrame(exit: {}, content: { Tabs(path: $path) })
                .onAppear { if pushed { path = [7] } }
        }
    }

    private func navigationBars(in view: UIView) -> [UINavigationBar] {
        let own = (view as? UINavigationBar).map { [$0] } ?? []
        return own + view.subviews.flatMap(navigationBars(in:))
    }

    /// The visible navigation bar's top in window coordinates, once the stack holds the root (and the pushed screen).
    private func navigationBarTop(pushed: Bool) -> (bar: CGFloat, safeTop: CGFloat)? {
        // A window on the host app's scene: one without a scene gets no safe area and lays out no navigation bar.
        guard let scene = UIApplication.shared.connectedScenes.first as? UIWindowScene else { return nil }
        let window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(rootView: Host(pushed: pushed))
        window.makeKeyAndVisible()
        defer { window.isHidden = true; window.rootViewController = nil }
        var found: UINavigationBar?
        for _ in 0..<60 {
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.05))
            found = navigationBars(in: window).first { bar in
                bar.window != nil && !bar.isHidden && bar.alpha > 0 && bar.bounds.height > 0
                    && bar.items?.count == (pushed ? 2 : 1)
            }
            if found != nil { break }
        }
        guard let bar = found else { return nil }
        // Let the push transition finish before measuring.
        for _ in 0..<20 {
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.05))
        }
        return (bar.convert(bar.bounds, to: window).minY, window.safeAreaInsets.top)
    }

    func testTheBannerStaysAboveTheRootScreensNavigationBar() throws {
        let measured = try XCTUnwrap(navigationBarTop(pushed: false))
        XCTAssertGreaterThan(measured.bar, measured.safeTop + 20, "the banner's height lies between the status bar and the bar")
    }

    func testTheBannerStaysAboveAPushedScreensNavigationBar() throws {
        let measured = try XCTUnwrap(navigationBarTop(pushed: true))
        XCTAssertGreaterThan(measured.bar, measured.safeTop + 20, "a pushed chat's back button sits below the banner")
    }
}
