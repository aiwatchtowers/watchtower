// Throwaway spike (board #3216). One WKWebView in a window, driven by JSON
// lines on stdin; answers JSON lines on stdout. Measures whether Playwright's
// injected script (aria snapshot with refs) runs in an isolated content world
// and whether native NSEvent clicks/keys reach pages as trusted input.
import AppKit
import WebKit

struct Cmd: Decodable {
    let id: Int
    let cmd: String
    var url: String?
    var ref: String?
    var text: String?
    var key: String?
    var js: String?
}

@MainActor
final class Spike: NSObject, WKNavigationDelegate, WKUIDelegate {
    let window: NSWindow
    let web: WKWebView
    let world = WKContentWorld.world(name: "agent")
    let boot: String?
    var navWaiters: [CheckedContinuation<String?, Never>] = []
    var navStarted = false
    var navDone = 0
    var dialogs: [String] = []
    var covers: [NSWindow] = []
    var direct = false

    init(injected: String?) {
        if let src = injected {
            boot = """
            (() => { if (globalThis.__pw) return; const module = {};
            \(src)
            globalThis.__pw = new (module.exports.InjectedScript())(globalThis, {isUnderTest: false, sdkLanguage: 'javascript', testIdAttributeName: 'data-testid', stableRafCount: 1, browserName: 'webkit', customEngines: []});
            })();
            """
        } else {
            boot = nil
        }
        let cfg = WKWebViewConfiguration()
        cfg.websiteDataStore = .nonPersistent()
        if let boot {
            cfg.userContentController.addUserScript(
                WKUserScript(source: boot, injectionTime: .atDocumentEnd, forMainFrameOnly: true, in: world))
        }
        // Trusted-input probe in the agent world: page scripts cannot see or change it.
        cfg.userContentController.addUserScript(WKUserScript(source: """
            globalThis.__ev = [];
            for (const t of ['click', 'keydown', 'input', 'mousedown'])
              document.addEventListener(t, e => { __ev.push(t + ':' + e.isTrusted); if (__ev.length > 200) __ev.shift(); }, true);
            """, injectionTime: .atDocumentStart, forMainFrameOnly: true, in: world))
        let frame = NSRect(x: 0, y: 0, width: 1280, height: 860)
        web = WKWebView(frame: frame, configuration: cfg)
        window = NSWindow(contentRect: frame, styleMask: [.titled, .resizable, .miniaturizable],
                          backing: .buffered, defer: false)
        super.init()
        web.navigationDelegate = self
        web.uiDelegate = self
        window.title = "WK spike"
        window.contentView = web
        window.setFrameOrigin(NSPoint(x: 40, y: 40))
        window.makeKeyAndOrderFront(nil)
        window.makeFirstResponder(web)
    }

    // MARK: navigation

    func webView(_ webView: WKWebView, didStartProvisionalNavigation navigation: WKNavigation!) { navStarted = true }
    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) { finishNav(nil) }
    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) { finishNav(error.localizedDescription) }
    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        finishNav(error.localizedDescription)
    }
    func webView(_ webView: WKWebView, runJavaScriptAlertPanelWithMessage message: String,
                 initiatedByFrame frame: WKFrameInfo) async { dialogs.append("alert:" + message) }
    func webView(_ webView: WKWebView, runJavaScriptConfirmPanelWithMessage message: String,
                 initiatedByFrame frame: WKFrameInfo) async -> Bool { dialogs.append("confirm:" + message); return true }

    private func finishNav(_ err: String?) {
        navDone += 1
        let w = navWaiters
        navWaiters = []
        for c in w { c.resume(returning: err) }
    }

    func waitNav(timeout: Double) async -> String? {
        await withCheckedContinuation { c in
            navWaiters.append(c)
            Task { @MainActor in
                try? await Task.sleep(for: .seconds(timeout))
                if let i = self.navWaiters.firstIndex(where: { _ in true }) {
                    let c = self.navWaiters.remove(at: i)
                    c.resume(returning: "timeout")
                }
            }
        }
    }

    // MARK: JS

    func js(_ body: String, args: [String: Any] = [:]) async throws -> Any? {
        if let boot {
            _ = try? await web.callAsyncJavaScript(boot, arguments: [:], in: nil, contentWorld: world)
        }
        return try await web.callAsyncJavaScript(body, arguments: args, in: nil, contentWorld: world)
    }

    // MARK: native input

    func viewPoint(_ x: Double, _ y: Double) -> NSPoint {
        let yy = web.isFlipped ? y : Double(web.bounds.height) - y
        return web.convert(NSPoint(x: x, y: yy), to: nil)
    }

    func nativeClick(_ x: Double, _ y: Double) {
        let p = viewPoint(x, y)
        let ts = ProcessInfo.processInfo.systemUptime
        let n = window.windowNumber
        if let m = NSEvent.mouseEvent(with: .mouseMoved, location: p, modifierFlags: [], timestamp: ts,
                                      windowNumber: n, context: nil, eventNumber: 0, clickCount: 0, pressure: 0) {
            window.sendEvent(m)
        }
        for t in [NSEvent.EventType.leftMouseDown, .leftMouseUp] {
            if let e = NSEvent.mouseEvent(with: t, location: p, modifierFlags: [], timestamp: ts,
                                          windowNumber: n, context: nil, eventNumber: 0, clickCount: 1, pressure: 1) {
                if direct { if t == .leftMouseDown { web.mouseDown(with: e) } else { web.mouseUp(with: e) } } else { window.sendEvent(e) }
            }
        }
    }

    func nativeKey(_ chars: String, code: UInt16) {
        let ts = ProcessInfo.processInfo.systemUptime
        for t in [NSEvent.EventType.keyDown, .keyUp] {
            if let e = NSEvent.keyEvent(with: t, location: .zero, modifierFlags: [], timestamp: ts,
                                        windowNumber: window.windowNumber, context: nil, characters: chars,
                                        charactersIgnoringModifiers: chars, isARepeat: false, keyCode: code) {
                if direct { if t == .keyDown { web.keyDown(with: e) } else { web.keyUp(with: e) } } else { window.sendEvent(e) }
            }
        }
    }

    func nativeType(_ text: String) {
        for ch in text { nativeKey(String(ch), code: 0) }
    }

    /// Resolves an aria ref, scrolls it into view and checks the centre hits it.
    func locate(_ ref: String) async throws -> [String: Any] {
        let r = try await js("""
            const el = ref.startsWith('css=') ? document.querySelector(ref.slice(4))
              : ref.startsWith('o') ? globalThis.__refs[Number(ref.slice(1)) - 1]
              : __pw.querySelector(__pw.parseSelector('aria-ref=' + ref), document, false);
            if (!el) return {found: false};
            el.scrollIntoView({block: 'center', inline: 'center'});
            await new Promise(r => setTimeout(r, 50));
            const b = el.getBoundingClientRect();
            const x = b.left + b.width / 2, y = b.top + b.height / 2;
            const hit = document.elementFromPoint(x, y);
            return {found: true, x, y, w: b.width, h: b.height, hits: !!hit && (hit === el || el.contains(hit) || hit.contains(el)), tag: el.tagName};
            """, args: ["ref": ref])
        return r as? [String: Any] ?? [:]
    }

    // MARK: commands

    func settle() async {
        navStarted = false
        let done = navDone
        try? await Task.sleep(for: .milliseconds(350))
        if navStarted && navDone == done { _ = await waitNav(timeout: 20) }
    }

    func run(_ c: Cmd) async -> [String: Any] {
        let t0 = Date()
        var out: [String: Any] = ["id": c.id, "cmd": c.cmd]
        do {
            let res: Any?
            switch c.cmd {
            case "navigate":
                web.load(URLRequest(url: URL(string: c.url ?? "about:blank")!))
                var err: String? = "timeout"
                for _ in 0..<300 {
                    try? await Task.sleep(for: .milliseconds(100))
                    if !web.isLoading {
                        let rs = try? await web.evaluateJavaScript("document.readyState") as? String
                        if rs == "complete" { err = nil; break }
                    }
                }
                res = ["url": web.url?.absoluteString ?? "", "title": web.title ?? "", "error": err ?? ""]
            case "snapshot":
                res = try await js("return __pw.ariaSnapshot(document.body, {mode: 'ai'});")
            case "probe":
                res = try await js("""
                    const t0 = performance.now(); let n = 0;
                    await new Promise(r => { const f = () => { n++; if (performance.now() - t0 < 1000) requestAnimationFrame(f); else r(); }; requestAnimationFrame(f); setTimeout(r, 1500); });
                    const t1 = performance.now(); await new Promise(r => setTimeout(r, 100));
                    return {raf: n, vis: document.visibilityState, t100: Math.round(performance.now() - t1)};
                    """)
            case "outline":
                res = try await js("""
                    const vis = el => { const b = el.getBoundingClientRect(); if (b.width < 1 || b.height < 1) return false;
                      const cs = getComputedStyle(el); return cs.visibility !== 'hidden' && cs.display !== 'none'; };
                    const name = el => (el.getAttribute('aria-label') || (el.labels && el.labels[0] && el.labels[0].innerText)
                      || el.getAttribute('placeholder') || el.getAttribute('title') || el.getAttribute('alt')
                      || (el.innerText || el.value || '')).replace(/\\s+/g, ' ').trim().slice(0, 80);
                    globalThis.__refs = [];
                    const sel = 'h1,h2,h3,a[href],button,input:not([type=hidden]),select,textarea,summary,[role=button],[role=link],[role=tab],[role=checkbox],[role=menuitem],[role=switch],[contenteditable=true]';
                    const out = []; const seen = new Set();
                    for (const el of document.querySelectorAll(sel)) {
                      if (!vis(el)) continue;
                      const tag = el.tagName.toLowerCase();
                      const role = el.getAttribute('role') || ({a: 'link', button: 'button', select: 'combobox', textarea: 'textbox', summary: 'button'}[tag])
                        || (tag === 'input' ? ({checkbox: 'checkbox', radio: 'radio', submit: 'button', button: 'button'}[el.type] || 'textbox') : tag);
                      const n = name(el);
                      if (/^h[1-3]$/.test(tag)) { out.push(`${tag} ${n}`); continue; }
                      const key = role + '|' + n; if (n && seen.has(key) && role === 'link') continue; seen.add(key);
                      __refs.push(el); const ref = 'o' + __refs.length;
                      let extra = '';
                      if (role === 'textbox' || role === 'combobox') extra = el.value ? ` = "${String(el.value).slice(0, 40)}"` : '';
                      if (role === 'checkbox' || role === 'radio') extra = el.checked ? ' [x]' : ' [ ]';
                      out.push(`  ${role} "${n}" [${ref}]${extra}`);
                    }
                    return out.join('\\n');
                    """)
            case "text":
                res = try await js("return document.body.innerText;")
            case "html":
                res = try await js("return document.documentElement.outerHTML;")
            case "tables":
                res = try await js("""
                    return [...document.querySelectorAll('table')].map(t => [...t.rows].map(r => [...r.cells].map(c => c.innerText.trim())));
                    """)
            case "click":
                let loc = try await locate(c.ref ?? "")
                if loc["found"] as? Bool == true, let x = loc["x"] as? Double, let y = loc["y"] as? Double {
                    nativeClick(x, y)
                    await settle()
                }
                res = loc
            case "type":
                let loc = try await locate(c.ref ?? "")
                if loc["found"] as? Bool == true, let x = loc["x"] as? Double, let y = loc["y"] as? Double {
                    nativeClick(x, y)
                    try? await Task.sleep(for: .milliseconds(100))
                    nativeType(c.text ?? "")
                    try? await Task.sleep(for: .milliseconds(150))
                }
                let v = try await js("return document.activeElement && document.activeElement.value;")
                res = ["locate": loc, "value": v ?? NSNull()]
            case "press":
                switch c.key ?? "" {
                case "Enter": nativeKey("\r", code: 36)
                case "Tab": nativeKey("\t", code: 48)
                default: nativeKey(c.key ?? "", code: 0)
                }
                await settle()
                res = ["url": web.url?.absoluteString ?? ""]
            case "eval":
                res = try await js(c.js ?? "return null;")
            case "events":
                res = try await js("const e = __ev.slice(); __ev.length = 0; return e;")
            case "dialogs":
                res = dialogs
                dialogs = []
            case "screenshot":
                let img = try await web.takeSnapshot(configuration: nil)
                let rep = img.tiffRepresentation.flatMap { NSBitmapImageRep(data: $0) }
                let png = rep?.representation(using: .png, properties: [:])
                res = ["w": img.size.width, "h": img.size.height, "pngBytes": png?.count ?? 0]
            case "url":
                res = ["url": web.url?.absoluteString ?? "", "title": web.title ?? ""]
            case "hide":
                window.orderOut(nil)
                res = ["visible": window.isVisible]
            case "offscreen":
                window.setFrameOrigin(NSPoint(x: -20000, y: -20000))
                window.canHide = false
                window.orderFront(nil)
                res = ["visible": window.isVisible, "onScreen": window.occlusionState.contains(.visible)]
            case "minimize":
                window.miniaturize(nil)
                try? await Task.sleep(for: .milliseconds(2500))
                res = ["mini": window.isMiniaturized, "occl": window.occlusionState.contains(.visible)]
            case "apphide":
                NSApp.hide(nil)
                try? await Task.sleep(for: .milliseconds(800))
                res = ["hidden": NSApp.isHidden, "occl": window.occlusionState.contains(.visible)]
            case "cover":
                let w = NSWindow(contentRect: window.frame.insetBy(dx: -40, dy: -40), styleMask: [.borderless], backing: .buffered, defer: false)
                w.backgroundColor = .black
                w.isOpaque = true
                w.level = .screenSaver
                w.orderFrontRegardless()
                covers.append(w)
                try? await Task.sleep(for: .milliseconds(2500))
                res = ["occl": window.occlusionState.contains(.visible)]
            case "direct":
                direct = true
                res = ["direct": true]
            case "deactivate":
                let fin = NSWorkspace.shared.runningApplications.first { $0.bundleIdentifier == "com.apple.finder" }
                fin?.activate()
                try? await Task.sleep(for: .milliseconds(1500))
                res = ["active": NSApp.isActive, "key": window.isKeyWindow]
            case "show":
                window.makeKeyAndOrderFront(nil)
                res = ["visible": window.isVisible]
            case "quit":
                NSApp.terminate(nil)
                res = nil
            default:
                throw NSError(domain: "spike", code: 1, userInfo: [NSLocalizedDescriptionKey: "unknown cmd"])
            }
            out["ok"] = true
            out["result"] = res ?? NSNull()
        } catch {
            out["ok"] = false
            out["error"] = "\(error)"
        }
        out["ms"] = Int(Date().timeIntervalSince(t0) * 1000)
        return out
    }
}

func emit(_ obj: [String: Any]) {
    let safe = JSONSerialization.isValidJSONObject(obj) ? obj : ["id": obj["id"] ?? 0, "ok": false, "error": "unencodable result"]
    if let d = try? JSONSerialization.data(withJSONObject: safe), let s = String(data: d, encoding: .utf8) {
        FileHandle.standardOutput.write((s + "\n").data(using: .utf8)!)
    }
}

let app = NSApplication.shared
app.setActivationPolicy(.regular)
var injected: String?
if let i = CommandLine.arguments.firstIndex(of: "--injected"), i + 1 < CommandLine.arguments.count {
    injected = try? String(contentsOfFile: CommandLine.arguments[i + 1], encoding: .utf8)
}

MainActor.assumeIsolated {
    let spike = Spike(injected: injected)
    app.activate(ignoringOtherApps: true)
    let queue = AsyncStream<Cmd> { cont in
        Thread {
            while let line = readLine() {
                guard let d = line.data(using: .utf8), let c = try? JSONDecoder().decode(Cmd.self, from: d) else { continue }
                cont.yield(c)
            }
            cont.finish()
        }.start()
    }
    Task { @MainActor in
        for await c in queue { emit(await spike.run(c)) }
        NSApp.terminate(nil)
    }
}
app.run()
