import DesignKit
import SwiftUI
import WatchtowerCore
import WebKit

/// The agent browser's panel (#3215): address, what is allowed, who has the wheel,
/// the page. The same beside a session and in the chat's inspector.
struct BrowserPanelView<Expand: View>: View {
    let model: BrowserPanelModel
    /// The session or chat, for the start page.
    let title: String
    var onClose: () -> Void
    @ViewBuilder let expand: () -> Expand

    var body: some View {
        VStack(spacing: 0) {
            BrowserAddressBar(model: model) {
                expand().buttonStyle(.borderless)
                Button("Close", systemImage: "xmark", action: onClose)
                    .labelStyle(.iconOnly)
                    .buttonStyle(.borderless)
                    .help("Close the panel; the browser keeps running")
            }
            if let line = model.grantLine {
                Text(line)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .truncationMode(.middle)
                    .help(line)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, Spacing.cozy)
                    .padding(.bottom, Spacing.compact)
            }
            if let status = model.status { BrowserStatusRow(model: model, status: status) }
            if let problem = model.problem {
                Text(problem)
                    .font(.caption)
                    .foregroundStyle(Tone.error)
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, Spacing.cozy)
                    .padding(.vertical, Spacing.compact)
            }
            if case let .signinPrompt(from, host) = model.state {
                BrowserSigninPrompt(model: model, from: from, host: host)
            }
            page
        }
        .detailBackground()
    }

    @ViewBuilder private var page: some View {
        if model.hasPage, let browser = model.browser {
            BrowserPageView(webView: browser.webView, placement: browser.placement)
                .overlay { BrowserActMarker(act: model.lastAct) }
        } else {
            SandboxedHTMLView(content: .page(BrowserStartPage.html(session: title)))
        }
    }
}

// MARK: - The start page

enum BrowserStartPage {
    /// `start.html` with the session's name in it.
    static func html(session: String) -> String {
        let bundle = AppBundle.resources
        let file = bundle.url(forResource: "start", withExtension: "html")
            ?? bundle.url(forResource: "start", withExtension: "html", subdirectory: "AgentBrowser")
        let page = file.flatMap { try? String(contentsOf: $0, encoding: .utf8) }
            ?? "<!doctype html><p>This is your agent's browser. Session {{session}}</p>"
        let escaped = session
            .replacingOccurrences(of: "&", with: "&amp;")
            .replacingOccurrences(of: "<", with: "&lt;")
            .replacingOccurrences(of: ">", with: "&gt;")
        return page.replacingOccurrences(of: "{{session}}", with: escaped)
    }
}

// MARK: - The address

/// Back, forward, reload and the address: read with its host in front, typed over
/// after a click.
private struct BrowserAddressBar<Trailing: View>: View {
    let model: BrowserPanelModel
    @ViewBuilder let trailing: () -> Trailing
    /// What the owner types; nil while he does not.
    @State private var draft: String?
    @State private var isRefused = false
    @FocusState private var isFocused: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: Spacing.compact) {
                button("Back", "chevron.left", model.canGoBack, model.back)
                button("Forward", "chevron.right", model.canGoForward, model.forward)
                button("Reload", "arrow.clockwise", model.canReload, model.reload)
                address
                if model.isLoading { ProgressView().controlSize(.small) }
                trailing()
            }
            if isRefused {
                Text(BrowserPanelModel.addressHint).font(.caption).foregroundStyle(Tone.error)
            }
        }
        .padding(.horizontal, Spacing.cozy)
        .padding(.vertical, Spacing.regular)
    }

    private func button(_ title: String, _ image: String, _ isEnabled: Bool, _ action: @escaping () -> Void) -> some View {
        Button(title, systemImage: image, action: action)
            .labelStyle(.iconOnly)
            .buttonStyle(.borderless)
            .disabled(!isEnabled)
            .help(title)
    }

    @ViewBuilder private var address: some View {
        if draft != nil {
            TextField("Address", text: Binding(get: { draft ?? "" }, set: { (draft, isRefused) = ($0, false) }))
                .textFieldStyle(.kit)
                .focused($isFocused)
                .onAppear { isFocused = true }
                .onSubmit(submit)
                .onExitCommand(perform: leave)
                .onChange(of: isFocused) { if !isFocused, !isRefused { leave() } }
        } else {
            Button { draft = model.address?.absoluteString ?? "" } label: {
                shown
                    .font(.callout)
                    .lineLimit(1)
                    .truncationMode(.tail)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, Spacing.regular)
                    .padding(.vertical, Spacing.small)
                    .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.control, style: .continuous))
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .disabled(!model.canNavigate)
            .help(model.canNavigate ? "Type an address" : "The agent has no site to open yet")
            .accessibilityLabel("Address")
            .accessibilityValue(model.address?.absoluteString ?? "")
        }
    }

    private var shown: Text {
        guard let url = model.address else { return Text("Address").foregroundStyle(.secondary) }
        let host = BrowserPanelModel.host(of: url)
        let rest = url.absoluteString.range(of: host).map { String(url.absoluteString[$0.upperBound...]) } ?? ""
        // Plain http is worth a look; https is the rule and not named.
        let scheme = url.scheme == "http" ? "http://" : ""
        return Text(scheme).foregroundStyle(Tone.warning)
            + Text(host).fontWeight(.semibold)
            + Text(rest == "/" ? "" : rest).foregroundStyle(.secondary)
    }

    private func submit() {
        guard model.go(to: draft ?? "") else {
            isRefused = true
            return
        }
        leave()
    }

    private func leave() { (draft, isRefused) = (nil, false) }
}

// MARK: - The wheel

/// Who has the wheel, and the buttons that change it.
private struct BrowserStatusRow: View {
    let model: BrowserPanelModel
    let status: BrowserPanelModel.Status

    var body: some View {
        HStack(spacing: Spacing.regular) {
            Text(text).font(.callout).lineLimit(2).fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: Spacing.small)
            buttons
        }
        .controlSize(.small)
        .padding(.horizontal, Spacing.cozy)
        .padding(.vertical, Spacing.compact)
        .background(tint.opacity(ChipTint.fillOpacity))
    }

    private var tint: Color { status == .agent ? .accentColor : Tone.warning }

    private var text: String {
        switch status {
        case .agent: "● The agent is using the browser"
        case .owner: "✋ You are using the browser · the agent waits"
        case let .signin(host): "🔑 Sign in to \(host), then press Done"
        }
    }

    @ViewBuilder private var buttons: some View {
        switch status {
        case .agent:
            Button("Take over", action: model.takeOver).buttonStyle(.kitSecondary)
            stop
        case .owner:
            // One prominent action: the offer's Allow comes first.
            if case .signinPrompt = model.state {
                Button("Give back to agent", action: model.giveBack).buttonStyle(.kitSecondary)
            } else {
                Button("Give back to agent", action: model.giveBack).buttonStyle(.kitPrimary)
            }
            stop
        case let .signin(host):
            Button("Open the sign-in page again", systemImage: "arrow.uturn.backward", action: model.loadSigninAgain)
                .labelStyle(.iconOnly)
                .buttonStyle(.borderless)
                .help("Open \(host) again")
            Button("Cancel") { model.signinCancel() }.buttonStyle(.kitSecondary)
            if case .signinPrompt = model.state {
                Button("Done") { model.signinDone() }.buttonStyle(.kitSecondary)
            } else {
                Button("Done") { model.signinDone() }.buttonStyle(.kitPrimary)
            }
        }
    }

    private var stop: some View {
        Button("Stop") { model.stop() }
            .buttonStyle(.kitSecondary)
            .help("Close the page and end the agent's access")
    }
}

/// The page sends the owner to a host he did not allow: allow it for the sign-in, or not.
private struct BrowserSigninPrompt: View {
    let model: BrowserPanelModel
    /// Empty when the owner typed the address: no page sent him.
    let from: String
    let host: String

    private var sentence: Text {
        from.isEmpty
            ? Text("\(Text(host).bold()) is not among the sites this browser may open.")
            : Text("\(from) sends the sign-in to ") + Text(host).bold() + Text(", which this browser is not allowed to open.")
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            sentence
                .font(.callout)
                .fixedSize(horizontal: false, vertical: true)
            if let failure = model.allowFailure {
                Text(failure)
                    .font(.caption)
                    .foregroundStyle(Tone.error)
                    .fixedSize(horizontal: false, vertical: true)
            }
            HStack(spacing: Spacing.regular) {
                Button("Allow \(host) for sign-in") { model.allow() }
                    .buttonStyle(.kitPrimary)
                    .disabled(model.isAllowing)
                Button("Not now", action: model.notNow)
                    .buttonStyle(.kitSecondary)
                    .disabled(model.isAllowing)
                if model.isAllowing {
                    ProgressView().controlSize(.small)
                    Text("Waits for the agent's step to end").font(.caption).foregroundStyle(.secondary)
                }
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Fill.card, in: RoundedRectangle(cornerRadius: Radius.container, style: .continuous))
        .padding(Spacing.cozy)
    }
}

// MARK: - The page

/// The browser's own web view, lent to this panel by `BrowserPlacement`.
private struct BrowserPageView: NSViewRepresentable {
    /// Another one after a new grant or a crash.
    let webView: WKWebView
    let placement: BrowserPlacement?

    func makeNSView(context: Context) -> BrowserPageContainer { BrowserPageContainer() }

    func updateNSView(_ container: BrowserPageContainer, context: Context) {
        container.show(webView, by: placement)
    }

    static func dismantleNSView(_ container: BrowserPageContainer, coordinator: ()) { container.letGo() }
}

final class BrowserPageContainer: NSView {
    private weak var webView: WKWebView?
    private weak var placement: BrowserPlacement?

    func show(_ webView: WKWebView, by placement: BrowserPlacement?) {
        guard self.webView !== webView else { return }
        letGo()
        (self.webView, self.placement) = (webView, placement)
        attach()
    }

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        attach()
    }

    private func attach() {
        guard window != nil, let webView else { return }
        placement?.attach(webView, to: self)
    }

    /// The panel goes. Not when another panel has the page by now, or the browser is closed.
    func letGo() {
        guard let webView, let placement, placement.container(of: webView) === self else { return }
        placement.attach(webView, to: nil)
        self.webView = nil
    }
}

/// Where the agent last clicked. Nothing at another size than it then had: the point
/// would be beside what was clicked.
struct BrowserActMarker: View {
    let act: BrowserPageFacts.Act?
    private static let side: CGFloat = 22

    var body: some View {
        GeometryReader { geometry in
            if let act, Self.fits(act, geometry.size) {
                Circle()
                    .fill(Color.accentColor.opacity(ChipTint.strokeOpacity))
                    .overlay(Circle().strokeBorder(Color.accentColor, lineWidth: Stroke.selection))
                    .frame(width: Self.side, height: Self.side)
                    .overlay(alignment: .leading) {
                        Text("agent: \(act.label)")
                            .font(.caption2.weight(.medium))
                            .foregroundStyle(.white)
                            .padding(.horizontal, Spacing.compact)
                            .padding(.vertical, Spacing.tight)
                            .background(Color.accentColor, in: Capsule())
                            .fixedSize()
                            .offset(x: Self.side + Spacing.small)
                    }
                    .position(act.point)
            }
        }
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }

    static func fits(_ act: BrowserPageFacts.Act, _ size: CGSize) -> Bool {
        abs(act.size.width - size.width) < 1 && abs(act.size.height - size.height) < 1
    }
}
