// Headless check of the Files pane's editor page (CodeEditorWeb/index.html),
// of the Monarch grammars in CodeEditorWeb/languages.js and of the TextMate
// highlighting in CodeEditorWeb/textmate.js. Run through
// scripts/editor-bridge-check.sh, which compiles this file and passes the
// CodeEditorWeb folder; it needs the Monaco build and the TextMate grammars
// from scripts/fetch-monaco.sh.
//
// The page is driven the way MonacoEditorView.Coordinator drives it
// (WatchtowerDesktop/Sources/Views/Workbench/CodeFilesPaneView.swift):
// served under wtcode://editor/, calls as `wt.fn(<JSON argument>)` through
// evaluateJavaScript, `wt.takePending()` read back as [[String: Any]], and
// the page's posts received on the "wt" message handler. "Typing" is a
// model edit made from the harness, which fires the same change listener a
// keystroke does.
//
// Manual tool, not part of any gate. Prints PASS/FAIL per check and exits
// non-zero on any failure.

import AppKit
import Foundation
import UniformTypeIdentifiers
import WebKit

// MARK: - Page plumbing

/// Mirrors CodeEditorSchemeHandler in
/// WatchtowerDesktop/Sources/Views/Workbench/CodeFilesPaneView.swift (served
/// from a folder instead of the app bundle) — keep the two in step.
final class FolderSchemeHandler: NSObject, WKURLSchemeHandler {
    let root: URL

    init(root: URL) {
        self.root = root.standardizedFileURL
    }

    func webView(_ webView: WKWebView, start task: any WKURLSchemeTask) {
        guard let url = task.request.url else {
            task.didFailWithError(URLError(.badURL))
            return
        }
        let file = root.appendingPathComponent(String(url.path.drop { $0 == "/" })).standardizedFileURL
        guard file.path.hasPrefix(root.path + "/"), let data = try? Data(contentsOf: file) else {
            task.didFailWithError(URLError(.fileDoesNotExist))
            return
        }
        let mime = UTType(filenameExtension: file.pathExtension)?.preferredMIMEType ?? "application/octet-stream"
        if let response = HTTPURLResponse(
            url: url, statusCode: 200, httpVersion: "HTTP/1.1",
            headerFields: ["Content-Type": mime, "Content-Length": String(data.count)]
        ) {
            task.didReceive(response)
        }
        task.didReceive(data)
        task.didFinish()
    }

    func webView(_ webView: WKWebView, stop task: any WKURLSchemeTask) {}
}

struct TextMessage {
    let id: String
    let text: String
    let base: Int
    let now: Bool
    let explicit: Bool
}

/// `definition {req, id, word, line, col, x, y}` — decoded as the
/// Coordinator does.
struct DefinitionMessage: Equatable {
    let req: Int
    let id: String
    let word: String
    let line: Int
    let col: Int
}

/// `usages {id, word, line, col}`
struct UsagesMessage: Equatable {
    let id: String
    let word: String
    let line: Int
    let col: Int
}

/// `cursor {id, line, col}`
struct CursorMessage: Equatable {
    let id: String
    let line: Int
    let col: Int
}

/// `selection {id, text, truncated, startLine, startCol, endLine, endCol}`
struct SelectionMessage: Equatable {
    let id: String
    let text: String
    let truncated: Bool
    let range: [Int]
}

@MainActor
final class Page: NSObject, WKScriptMessageHandler, WKNavigationDelegate {
    let webView: WKWebView
    var ready = false
    var texts: [TextMessage] = []
    var definitions: [DefinitionMessage] = []
    var cursors: [CursorMessage] = []
    var usages: [UsagesMessage] = []
    var selections: [SelectionMessage] = []
    var scrolls: [String] = []
    var askAIs: [String] = []
    /// The diff page's `comment {startLine, endLine, side}` posts.
    var comments: [[String: Any]] = []
    /// The diff page's `ask {startLine, endLine, side}` posts.
    var asks: [[String: Any]] = []
    /// The diff page's `undo {hunkId}` posts.
    var undos: [String] = []
    /// `editable {on}`: whether the page's focus takes text (dictation.js).
    var editable: [Bool] = []
    var errors: [String] = []
    var loadError: String?

    init(root: URL) {
        let config = WKWebViewConfiguration()
        config.setURLSchemeHandler(FolderSchemeHandler(root: root), forURLScheme: "wtcode")
        webView = WKWebView(frame: NSRect(x: 0, y: 0, width: 800, height: 600), configuration: config)
        super.init()
        config.userContentController.add(self, name: "wt")
        webView.navigationDelegate = self
    }

    func load(_ page: String = "index.html") {
        webView.load(URLRequest(url: URL(string: "wtcode://editor/\(page)")!))
    }

    func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage) {
        guard let body = message.body as? [String: Any], let type = body["type"] as? String else { return }
        switch type {
        case "ready":
            ready = true
        case "text":
            // Decoded exactly as the Coordinator does; a malformed post is an error here.
            guard let id = body["id"] as? String, let text = body["text"] as? String, let base = body["base"] as? Int else {
                errors.append("malformed text message: \(body)")
                return
            }
            texts.append(TextMessage(
                id: id, text: text, base: base,
                now: body["now"] as? Bool ?? false, explicit: body["explicit"] as? Bool ?? false
            ))
        case "definition":
            guard let req = body["req"] as? Int, let id = body["id"] as? String, let word = body["word"] as? String,
                  let line = body["line"] as? Int, let col = body["col"] as? Int,
                  body["x"] is Double || body["x"] is Int, body["y"] is Double || body["y"] is Int else {
                errors.append("malformed definition message: \(body)")
                return
            }
            definitions.append(DefinitionMessage(req: req, id: id, word: word, line: line, col: col))
        case "usages":
            guard let id = body["id"] as? String, let word = body["word"] as? String,
                  let line = body["line"] as? Int, let col = body["col"] as? Int else {
                errors.append("malformed usages message: \(body)")
                return
            }
            usages.append(UsagesMessage(id: id, word: word, line: line, col: col))
        case "cursor":
            guard let id = body["id"] as? String, let line = body["line"] as? Int, let col = body["col"] as? Int else {
                errors.append("malformed cursor message: \(body)")
                return
            }
            cursors.append(CursorMessage(id: id, line: line, col: col))
        case "selection":
            guard let id = body["id"] as? String, let text = body["text"] as? String,
                  let truncated = body["truncated"] as? Bool,
                  let startLine = body["startLine"] as? Int, let startCol = body["startCol"] as? Int,
                  let endLine = body["endLine"] as? Int, let endCol = body["endCol"] as? Int else {
                errors.append("malformed selection message: \(body)")
                return
            }
            selections.append(SelectionMessage(id: id, text: text, truncated: truncated,
                                               range: [startLine, startCol, endLine, endCol]))
        case "scroll":
            guard let id = body["id"] as? String else {
                errors.append("malformed scroll message: \(body)")
                return
            }
            scrolls.append(id)
        case "askAI":
            guard let id = body["id"] as? String else {
                errors.append("malformed askAI message: \(body)")
                return
            }
            askAIs.append(id)
        case "comment":
            // Decoded as MonacoDiffView.Coordinator does.
            guard body["startLine"] is Int, body["endLine"] is Int, body["side"] is String else {
                errors.append("malformed comment message: \(body)")
                return
            }
            comments.append(body)
        case "ask":
            // Decoded as MonacoDiffView.Coordinator does.
            guard body["startLine"] is Int, body["endLine"] is Int, body["side"] is String else {
                errors.append("malformed ask message: \(body)")
                return
            }
            asks.append(body)
        case "undo":
            // Decoded as MonacoDiffView.Coordinator does: a string hunk id.
            guard let id = body["hunkId"] as? String else {
                errors.append("malformed undo message: \(body)")
                return
            }
            undos.append(id)
        case "editable":
            guard let on = body["on"] as? Bool else {
                errors.append("malformed editable message: \(body)")
                return
            }
            editable.append(on)
        case "error":
            errors.append((body["message"] as? String) ?? "error without a message")
        default:
            errors.append("unknown message type \(type)")
        }
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: any Error) {
        loadError = error.localizedDescription
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: any Error) {
        loadError = error.localizedDescription
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        loadError = "the web content process terminated"
    }

    /// evaluateJavaScript in its completion-handler form — the form the
    /// Coordinator's `call` uses. An error is recorded and fails the run's
    /// last check (in the app it would land in `editorErrors`). The harness's
    /// own probe scripts end in a value.
    func eval(_ script: String) async -> Any? {
        await withCheckedContinuation { continuation in
            webView.evaluateJavaScript(script) { [weak self] result, error in
                if let error { self?.errors.append("evaluateJavaScript: \(error.localizedDescription) — \(script.prefix(80))") }
                continuation.resume(returning: result)
            }
        }
    }

    /// The Coordinator's `call`: `fn(arg)` with the argument JSON-encoded,
    /// through the completion-handler evaluateJavaScript, nothing appended.
    func call(_ function: String, _ argument: Any) async {
        _ = await eval("\(function)(\(jsonArgument(argument)))")
    }

    /// The Coordinator's `takePending(from:)`: the async throwing
    /// evaluateJavaScript, the result read as [[String: Any]].
    func takePending() async -> [(id: String, text: String, base: Int)] {
        let raw: [[String: Any]]
        do {
            raw = try await webView.evaluateJavaScript("wt.takePending()") as? [[String: Any]] ?? []
        } catch {
            errors.append("wt.takePending failed: \(error.localizedDescription)")
            return []
        }
        return raw.compactMap { item in
            guard let id = item["id"] as? String, let text = item["text"] as? String, let base = item["base"] as? Int else {
                errors.append("malformed takePending item: \(item)")
                return nil
            }
            return (id, text, base)
        }
    }

    func evalString(_ script: String) async -> String? { await eval(script) as? String }
    func evalInt(_ script: String) async -> Int? { await eval(script) as? Int }

    /// callAsyncJavaScript: `body` may `await`; its `return` is the result.
    func evalAsync(_ body: String) async -> Any? {
        do {
            return try await webView.callAsyncJavaScript(body, contentWorld: .page)
        } catch {
            errors.append("callAsyncJavaScript: \(error.localizedDescription) — \(body.prefix(80))")
            return nil
        }
    }
}

// MARK: - Harness helpers injected into the page

let helpers = #"""
window.__h = {
  // The editor mouse and decorations act on: the page's first editor, or
  // `__h.target` (the diff page sets its modified editor).
  target: null,
  editor: function () { return __h.target || monaco.editor.getEditors()[0]; },
  model: function (id) {
    return monaco.editor.getModels().filter(function (m) { return m.uri.path.indexOf("/" + id + "/") === 0; })[0] || null;
  },
  type: function (id, text) {
    var m = __h.model(id);
    if (!m) { return false; }
    var end = m.getFullModelRange().getEndPosition();
    m.applyEdits([{ range: new monaco.Range(end.lineNumber, end.column, end.lineNumber, end.column), text: text }]);
    return true;
  },
  value: function (id) { var m = __h.model(id); return m ? m.getValue() : null; },
  lang: function (id) { var m = __h.model(id); return m ? m.getLanguageId() : null; },
  eol: function (id) { var m = __h.model(id); return m ? m.getEOL() : null; },
  count: function () { return monaco.editor.getModels().length; },
  cursor: function () {
    var p = monaco.editor.getEditors()[0].getPosition();
    return p ? p.lineNumber + ":" + p.column : "";
  },
  wordAtCursor: function () {
    var e = monaco.editor.getEditors()[0];
    var p = e.getPosition();
    var w = p && e.getModel() ? e.getModel().getWordAtPosition(p) : null;
    return w ? w.word : "";
  },
  // A mouse event at line:col of the editor, the way a real one reaches
  // Monaco's view (pointerdown records the pointer, mousedown hit-tests).
  mouse: function (types, line, col, meta) {
    var e = __h.editor();
    e.layout();
    var p = e.getScrolledVisiblePosition({ lineNumber: line, column: col });
    if (!p) { return false; }
    var rect = e.getDomNode().getBoundingClientRect();
    var x = rect.left + p.left + 2, y = rect.top + p.top + p.height / 2;
    var target = document.elementFromPoint(x, y) || e.getDomNode().querySelector(".view-lines");
    types.forEach(function (type) {
      var init = { clientX: x, clientY: y, metaKey: !!meta, button: 0, buttons: type.indexOf("up") >= 0 ? 0 : 1,
        bubbles: true, cancelable: true, view: window, detail: 1 };
      var ev = type.indexOf("pointer") === 0 ? new PointerEvent(type, Object.assign({ pointerId: 1, pointerType: "mouse", isPrimary: true }, init))
        : new MouseEvent(type, init);
      target.dispatchEvent(ev);
    });
    return true;
  },
  click: function (line, col, meta) { return __h.mouse(["pointerdown", "mousedown", "pointerup", "mouseup"], line, col, meta); },
  hover: function (line, col, meta) { return __h.mouse(["mousemove"], line, col, meta); },
  // Decorations of the model on screen carrying `cls` as their inline class.
  decorations: function (cls) {
    var m = __h.editor().getModel();
    if (!m) { return -1; }
    return m.getAllDecorations().filter(function (d) { return d.options.inlineClassName === cls; })
      .map(function (d) { return d.range.startLineNumber + ":" + d.range.startColumn + "-" + d.range.endColumn; });
  },
  // Every default keybinding of the editor as "chord<TAB>command", read off
  // Monaco's keybinding service (internal; pinned with the Monaco version).
  keybindings: function () {
    var svc = monaco.editor.getEditors()[0]._standaloneKeybindingService;
    if (!svc) { return null; }
    return svc._getResolver().getKeybindings().filter(function (it) { return it.resolvedKeybinding && it.command; })
      .map(function (it) { return it.resolvedKeybinding.getUserSettingsLabel() + "\t" + it.command; });
  },
  select: function (l1, c1, l2, c2) {
    monaco.editor.getEditors()[0].setSelection(new monaco.Range(l1, c1, l2, c2));
    return true;
  },
  // Cmd+I typed into the editor's text area, as a keystroke reaches it.
  cmdI: function () {
    var e = monaco.editor.getEditors()[0];
    e.focus();
    var target = e.getContainerDomNode().querySelector('textarea') || document.activeElement;
    var ev = new KeyboardEvent('keydown', { key: 'i', code: 'KeyI', keyCode: 73, metaKey: true, bubbles: true, cancelable: true });
    target.dispatchEvent(ev);
    return ev.defaultPrevented;
  },
  // The inline diff's new-text zones in the editor's DOM.
  proposalZones: function () {
    return Array.prototype.map.call(document.querySelectorAll('.wt-proposal-new'), function (n) { return n.textContent; });
  },
  readOnly: function () { return monaco.editor.getEditors()[0].getOption(monaco.editor.EditorOption.readOnly); },
  undo: function (id) { var m = __h.model(id); if (!m) { return false; } m.undo(); return true; },
  onScreen: function () {
    var m = monaco.editor.getEditors()[0].getModel();
    return m ? m.uri.path.split("/")[1] : "";
  },
  detect: function (path, text) {
    var m = monaco.editor.createModel(text, undefined, monaco.Uri.file("/detect/" + path));
    var id = m.getLanguageId();
    m.dispose();
    return id;
  },
  // [type] for each needle: the token covering the needle's first character
  // on its line, with Monarch's ".<language>" postfix dropped.
  tokens: function (text, lang, needles) {
    var lines = text.split("\n");
    var tokens = monaco.editor.tokenize(text, lang);
    return needles.map(function (needle) {
      for (var l = 0; l < lines.length; l++) {
        var col = lines[l].indexOf(needle[1]);
        if (needle[0] !== l || col < 0) { continue; }
        var hit = null;
        tokens[l].forEach(function (t) { if (t.offset <= col) { hit = t; } });
        if (!hit) { return "<none>"; }
        var suffix = "." + lang;
        var type = hit.type;
        return type.slice(-suffix.length) === suffix ? type.slice(0, -suffix.length) : type;
      }
      return "<needle not found>";
    });
  }
};
true;
"""#

// MARK: - Checks

var failures = 0
var passes = 0

func check(_ name: String, _ condition: Bool, _ detail: @autoclosure () -> String = "") {
    if condition {
        passes += 1
        print("PASS  \(name)")
    } else {
        failures += 1
        let more = detail()
        print("FAIL  \(name)\(more.isEmpty ? "" : " — \(more)")")
    }
}

@MainActor
func wait(_ timeout: Double, until condition: () -> Bool) async -> Bool {
    let deadline = Date().addingTimeInterval(timeout)
    while !condition() {
        if Date() > deadline { return false }
        try? await Task.sleep(nanoseconds: 10_000_000)
    }
    return true
}

@MainActor
func pause(_ seconds: Double) async {
    try? await Task.sleep(nanoseconds: UInt64(seconds * 1_000_000_000))
}

/// A value as a JavaScript literal: JSON-encoded inside an array, the
/// brackets dropped (the Coordinator's `call` encoding).
func jsonArgument(_ value: Any) -> String {
    let data = try! JSONSerialization.data(withJSONObject: [value], options: [.fragmentsAllowed])
    return String(String(data: data, encoding: .utf8)!.dropFirst().dropLast())
}

@MainActor
func protocolChecks(_ page: Page) async {
    // show
    await page.call("wt.show", ["id": "a", "path": "main.go", "text": "package main\n", "rev": 1])
    check("show: puts the file on screen", await page.evalString("__h.onScreen()") == "a")
    check("show: language from the path", await page.evalString("__h.lang('a')") == "go")
    check("show: sends no text", page.texts.isEmpty)

    // edit revisions and the 300 ms debounce
    _ = await page.eval("__h.type('a', 'x'); true")
    await pause(0.1)
    check("edit: nothing sent before the debounce", page.texts.isEmpty)
    let sent = await wait(3) { page.texts.count == 1 }
    let first = page.texts.first
    check("edit: sent after the debounce", sent && first?.id == "a" && first?.text == "package main\nx",
          "\(page.texts)")
    check("edit: tagged with the shown revision, not now/explicit",
          first?.base == 1 && first?.now == false && first?.explicit == false, "\(String(describing: first))")
    page.texts.removeAll()

    // takePending
    _ = await page.eval("__h.type('a', 'y'); true")
    let taken = await page.takePending()
    check("takePending: hands over the unsent edit",
          taken.count == 1 && taken.first?.id == "a" && taken.first?.text == "package main\nxy" && taken.first?.base == 1,
          "\(taken)")
    await pause(0.6)
    check("takePending: the handed-over edit is not sent again", page.texts.isEmpty, "\(page.texts)")
    check("takePending: nothing left after", await page.takePending().isEmpty)

    // reload replace, nothing unsent
    await page.call("wt.reload", ["id": "a", "text": "package disk\n", "rev": 2, "mode": "replace"])
    check("reload replace: takes the disk text", await page.evalString("__h.value('a')") == "package disk\n")
    await pause(0.5)
    check("reload replace: sends no text", page.texts.isEmpty, "\(page.texts)")
    _ = await page.eval("__h.type('a', 'z'); true")
    let rebased = await page.takePending()
    check("reload replace: the next edit carries the new revision", rebased.first?.base == 2, "\(rebased)")

    // reload replace with an unsent edit: the edit goes out on its old base and is kept
    _ = await page.eval("__h.type('a', 'q'); true")
    await page.call("wt.reload", ["id": "a", "text": "package other\n", "rev": 3, "mode": "replace"])
    check("reload replace + unsent edit: sends it at once on its old base",
          page.texts.count == 1 && page.texts.first?.base == 2 && page.texts.first?.now == true
              && page.texts.first?.text == "package disk\nzq",
          "\(page.texts)")
    check("reload replace + unsent edit: keeps the edit", await page.evalString("__h.value('a')") == "package disk\nzq")
    page.texts.removeAll()
    _ = await page.eval("__h.type('a', '1'); true")
    let stillOld = await page.takePending()
    check("reload replace + unsent edit: keeps the old base", stillOld.first?.base == 2, "\(stillOld)")

    // reload force with an unsent edit: the disk wins, nothing is sent
    _ = await page.eval("__h.type('a', '2'); true")
    await page.call("wt.reload", ["id": "a", "text": "package forced\n", "rev": 4, "mode": "force"])
    check("reload force: takes the text over an unsent edit", await page.evalString("__h.value('a')") == "package forced\n")
    await pause(0.5)
    check("reload force: sends nothing", page.texts.isEmpty, "\(page.texts)")
    check("reload force: drops the unsent edit", await page.takePending().isEmpty)
    _ = await page.eval("__h.type('a', '3'); true")
    let forced = await page.takePending()
    check("reload force: the next edit carries the new revision", forced.first?.base == 4, "\(forced)")

    // reload rebase with an unsent edit: text kept, new base, sent at once
    _ = await page.eval("__h.type('a', '4'); true")
    await page.call("wt.reload", ["id": "a", "text": "ignored\n", "rev": 5, "mode": "rebase"])
    check("reload rebase: keeps the text", await page.evalString("__h.value('a')") == "package forced\n34")
    check("reload rebase: sends the unsent edit at once on the new base",
          page.texts.count == 1 && page.texts.first?.base == 5 && page.texts.first?.now == true
              && page.texts.first?.text == "package forced\n34",
          "\(page.texts)")
    page.texts.removeAll()

    // reload rebase, nothing unsent
    await page.call("wt.reload", ["id": "a", "text": "ignored\n", "rev": 6, "mode": "rebase"])
    await pause(0.5)
    check("reload rebase (nothing unsent): sends nothing", page.texts.isEmpty, "\(page.texts)")
    _ = await page.eval("__h.type('a', '5'); true")
    let rebasedAgain = await page.takePending()
    check("reload rebase (nothing unsent): the next edit carries the new revision",
          rebasedAgain.first?.base == 6, "\(rebasedAgain)")

    // reload of an unknown id is ignored
    let before = await page.evalInt("__h.count()")
    await page.call("wt.reload", ["id": "nope", "text": "x", "rev": 1, "mode": "force"])
    check("reload: an unknown id is ignored", await page.evalInt("__h.count()") == before && page.errors.isEmpty)

    // tab switch flushes the previous file's edit with now
    _ = await page.eval("__h.type('a', '6'); true")
    await page.call("wt.show", ["id": "b", "path": "notes.toml", "text": "a = 1\r\nb = 2\r\n", "rev": 7])
    check("show (switch): sends the previous file's edit at once",
          page.texts.count == 1 && page.texts.first?.id == "a" && page.texts.first?.now == true, "\(page.texts)")
    page.texts.removeAll()
    check("show (switch): the new file is on screen", await page.evalString("__h.onScreen()") == "b")
    check("show: keeps CRLF line endings", await page.evalString("__h.eol('b')") == "\r\n")
    _ = await page.eval("__h.type('b', 'c = 3\\r\\n'); true")
    let crlf = await page.takePending()
    check("edit: CRLF text comes back as CRLF", crlf.first?.text == "a = 1\r\nb = 2\r\nc = 3\r\n", "\(crlf)")

    // switching back reuses the model (undo, cursor and scroll survive)
    let models = await page.evalInt("__h.count()")
    await page.call("wt.show", ["id": "a", "path": "main.go", "text": "stale text Swift holds\n", "rev": 1])
    let backText = await page.evalString("__h.value('a')")
    let backCount = await page.evalInt("__h.count()")
    check("show (back): reuses the model, keeps its text over what show sent",
          backText == "package forced\n3456" && backCount == models, "\(String(describing: backText)), \(String(describing: backCount)) models")
    _ = await page.eval("__h.type('a', '7'); true")
    let reused = await page.takePending()
    check("show (back): the model keeps its revision", reused.first?.base == 6, "\(reused)")

    // explicit save (Cmd+S) and blur
    _ = await page.eval("""
        (function () {
          var e = monaco.editor.getEditors()[0];
          e.focus();
          var target = e.getContainerDomNode().querySelector('textarea') || document.activeElement;
          target.dispatchEvent(new KeyboardEvent('keydown', { key: 's', code: 'KeyS', keyCode: 83, metaKey: true, bubbles: true, cancelable: true }));
          return true;
        })()
        """)
    let saved = await wait(1) { !page.texts.isEmpty }
    check("Cmd+S: sends the file on screen at once, explicit",
          saved && page.texts.first?.id == "a" && page.texts.first?.now == true && page.texts.first?.explicit == true,
          "\(page.texts)")
    page.texts.removeAll()
    _ = await page.eval("__h.type('b', 'd = 4'); __h.type('a', '8'); window.dispatchEvent(new Event('blur')); true")
    let flushedIDs = Set(page.texts.map(\.id))
    check("blur: sends every unsent edit at once",
          flushedIDs == ["a", "b"] && page.texts.allSatisfy { $0.now && !$0.explicit }, "\(page.texts)")
    page.texts.removeAll()

    // rename: new language, same model, the probe model is disposed
    let countBeforeRename = await page.evalInt("__h.count()")
    await page.call("wt.rename", ["id": "a", "path": "build/Makefile"])
    check("rename: the language follows the new name", await page.evalString("__h.lang('a')") == "makefile")
    let renamedText = await page.evalString("__h.value('a')")
    let renamedCount = await page.evalInt("__h.count()")
    check("rename: keeps the text and leaves no probe model",
          renamedText == "package forced\n345678" && renamedCount == countBeforeRename,
          "\(String(describing: renamedText)), \(String(describing: renamedCount)) models")
    await page.call("wt.rename", ["id": "b", "path": ".env.local"])
    check("rename: a file off screen changes language too", await page.evalString("__h.lang('b')") == "dotenv")

    // text that would break hand-escaping survives the JSON-encoded call
    let tricky = "quote \" backslash \\ </script> \u{2028} line sep, emoji \u{1F600}, tab\t\n"
    await page.call("wt.show", ["id": "c", "path": "tricky.txt", "text": tricky, "rev": 1])
    check("show: arbitrary text round-trips through the JSON-encoded call",
          await page.evalString("__h.value('c')") == tricky)

    // reveal (Open Quickly): the cursor on line:col of the file on screen;
    // a file off screen takes it when it is shown
    await page.call("wt.reveal", ["id": "c", "line": 1, "col": 7])
    check("reveal: puts the cursor on line:col", await page.evalString("__h.cursor()") == "1:7")
    await page.call("wt.reveal", ["id": "c", "line": 99, "col": 99])
    check("reveal: a line past the end lands on the last line", await page.evalString("__h.cursor()") == "2:1")
    await page.call("wt.reveal", ["id": "a", "line": 2, "col": 3])
    check("reveal: a file off screen stays off screen", await page.evalString("__h.onScreen()") == "c")
    await page.call("wt.show", ["id": "a", "path": "build/Makefile", "text": "ignored\n", "rev": 6])
    check("reveal: taken when the file is shown", await page.evalString("__h.cursor()") == "2:3")
    await page.call("wt.reveal", ["id": "never-opened", "line": 1, "col": 1])
    check("reveal: an unknown id is harmless", page.errors.isEmpty, "\(page.errors)")
    await page.call("wt.show", ["id": "c", "path": "tricky.txt", "text": tricky, "rev": 1])

    // close
    _ = await page.eval("__h.type('b', 'e'); true")
    let countBeforeClose = await page.evalInt("__h.count()") ?? 0
    await page.call("wt.close", "b")
    check("close: sends the closing file's unsent edit at once",
          page.texts.count == 1 && page.texts.first?.id == "b" && page.texts.first?.now == true, "\(page.texts)")
    page.texts.removeAll()
    let closedCount = await page.evalInt("__h.count()")
    let closedGone = await page.eval("__h.model('b') === null") as? Bool
    check("close: disposes the model", closedCount == countBeforeClose - 1 && closedGone == true)
    check("close: an off-screen close leaves the screen alone", await page.evalString("__h.onScreen()") == "c")
    await page.call("wt.close", "c")
    check("close: closing the file on screen clears the editor", await page.evalString("__h.onScreen()") == "")
    await page.call("wt.close", "never-opened")
    check("close: an unknown id is harmless", page.errors.isEmpty, "\(page.errors)")
    check("close: nothing pending afterwards", await page.takePending().isEmpty)

    // reopening a closed id starts fresh from what Swift sends
    await page.call("wt.show", ["id": "b", "path": ".env.local", "text": "FRESH=1\n", "rev": 9])
    check("show after close: a new model with the given text", await page.evalString("__h.value('b')") == "FRESH=1\n")
    _ = await page.eval("__h.type('b', 'x'); true")
    let fresh = await page.takePending()
    check("show after close: the new model carries the given revision", fresh.first?.base == 9, "\(fresh)")

    // show(null)
    _ = await page.eval("__h.type('b', 'y'); true")
    await page.call("wt.show", NSNull())
    check("show(null): clears the editor", await page.evalString("__h.onScreen()") == "")
    check("show(null): keeps the model", await page.evalString("__h.value('b')") == "FRESH=1\nxy")
    let afterNull = await page.takePending()
    check("show(null): an unsent edit stays pending", afterNull.count == 1 && afterNull.first?.id == "b", "\(afterNull)")
    await page.call("wt.close", "b")
    await page.call("wt.close", "a")
    page.texts.removeAll()
}

@MainActor
func detectionChecks(_ page: Page) async {
    let cases: [(path: String, text: String, expected: String)] = [
        (".zshrc", "", "shell"),
        ("tool", "#!/bin/bash\necho hi\n", "shell"),
        ("tool", "#!/usr/bin/env python3\nprint(1)\n", "python"),
        ("tool", "#!/usr/bin/env node\n", "javascript"),
        ("Podfile", "", "ruby"),
        ("Info.plist", "", "xml"),
        ("app.entitlements", "", "xml"),
        ("settings.jsonc", "", "json"),
        ("Dockerfile.dev", "", "dockerfile"),
        ("Jenkinsfile", "", "java"),
        (".env", "", "dotenv"),
        (".env.production", "", "dotenv"),
        ("Makefile", "", "makefile"),
        ("rules.mk", "", "makefile"),
        ("Cargo.lock", "", "toml"),
        ("pyproject.toml", "", "toml"),
        (".gitignore", "", "ignore"),
        ("CODEOWNERS", "", "ignore"),
        ("go.mod", "", "gomod"),
        ("go.sum", "", "gomod"),
        ("fix.patch", "", "diff"),
        ("server.log", "", "log"),
        ("server.log.1", "", "log"),
        ("data.csv", "", "csv"),
        ("data.tsv", "", "tsv"),
        ("App.tsx", "", "typescriptreact"),
        ("app.ts", "", "typescript")
    ]
    for item in cases {
        let got = await page.evalString("__h.detect(\(jsonArgument(item.path)), \(jsonArgument(item.text)))")
        let shebang = item.text.hasPrefix("#!") ? " (\(item.text.split(separator: "\n")[0]))" : ""
        check("language: \(item.path)\(shebang) → \(item.expected)", got == item.expected, "got \(got ?? "nil")")
    }
}

@MainActor
func tokenChecks(_ page: Page) async {
    // (language, sample, [(line, needle, expected token class)])
    let samples: [(String, String, [(Int, String, String)])] = [
        ("dotenv", "export API_KEY=\"x${HOME}\" # note\nPORT=8080\nDEBUG=true\n", [
            (0, "export", "keyword"), (0, "API_KEY", "variable"), (0, "=", "delimiter"),
            (0, "${HOME}", "variable.predefined"), (0, "# note", "comment"),
            (1, "8080", "number"), (2, "true", "keyword")
        ]),
        ("makefile", "CC := clang\n.PHONY: build\nbuild: main.o\n\t@echo $(CC) $@\n# note\n", [
            (0, "CC", "variable"), (0, ":=", "operator"), (1, ".PHONY", "keyword"),
            (2, "build", "type"), (3, "@", "keyword"), (3, "echo", "keyword"),
            (3, "$(", "variable.predefined"), (3, "$@", "variable.predefined"), (4, "# note", "comment")
        ]),
        ("toml", "[package]\nname = \"wt\" # c\nversion = 1.5\nok = true\nwhen = 2026-01-02\n", [
            (0, "[package]", "type"), (1, "name", "variable"), (1, "\"wt\"", "string"), (1, "# c", "comment"),
            (2, "1.5", "number"), (3, "true", "keyword"), (4, "2026-01-02", "number")
        ]),
        ("ignore", "# c\n!keep.txt\n**/*.log\n[ab].tmp\n/docs @team\n", [
            (0, "# c", "comment"), (1, "!", "keyword"), (2, "**", "keyword"),
            (3, "[ab]", "regexp"), (4, "@team", "type")
        ]),
        ("gomod", "module example.com/x\n\ngo 1.25\nrequire example.com/y v1.2.3 // indirect\n", [
            (0, "module", "keyword"), (0, "example.com/x", "string"), (2, "1.25", "number"),
            (3, "v1.2.3", "number"), (3, "// indirect", "comment")
        ]),
        ("diff", "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@ func\n-old\n+new\n context\n", [
            (0, "diff", "diff.meta"), (1, "---", "diff.meta"), (2, "+++", "diff.meta"),
            (3, "@@ -1 +1 @@", "diff.hunk"), (3, " func", "comment"),
            (4, "-old", "deleted"), (5, "+new", "inserted"), (6, " context", "")
        ]),
        ("log", "2026-01-02 03:04:05 ERROR failed user=a\nWarning: low\nINFO ok\ndebug 42\n", [
            (0, "2026-01-02", "log.date"), (0, "ERROR", "log.error"), (0, "user", "variable"),
            (1, "Warning", "log.warn"), (2, "INFO", "log.info"), (3, "debug", "log.debug"), (3, "42", "number")
        ]),
        ("csv", "a,b,c,d,e,f,g\n1,\"x,y\",3\n", [
            (0, "a", "csv.c0"), (0, ",", "delimiter"), (0, "b", "csv.c1"), (0, "c", "csv.c2"),
            (0, "f", "csv.c5"), (0, "g", "csv.c0"), (1, "1", "csv.c0"), (1, "\"x,y\"", "csv.c1"), (1, "3", "csv.c2")
        ]),
        ("tsv", "a\tb\tc\n1\t2\n", [
            (0, "a", "csv.c0"), (0, "\t", "delimiter"), (0, "b", "csv.c1"), (0, "c", "csv.c2"), (1, "1", "csv.c0")
        ])
    ]
    for (language, sample, needles) in samples {
        let array = needles.map { "[\($0.0), \(jsonArgument($0.1))]" }.joined(separator: ", ")
        let got = await page.eval("__h.tokens(\(jsonArgument(sample)), \(jsonArgument(language)), [\(array)])") as? [String] ?? []
        for (index, needle) in needles.enumerated() {
            let actual = index < got.count ? got[index] : "<missing>"
            let shown = needle.1.replacingOccurrences(of: "\t", with: "\\t")
            check("tokens \(language): \"\(shown)\" → \(needle.2.isEmpty ? "(plain)" : needle.2)",
                  actual == needle.2, "got \(actual.isEmpty ? "(plain)" : actual)")
        }
    }
    // setTheme falls back silently on an unknown name, so a theme counts as
    // defined only when Monaco's generated token colours include a colour
    // that only its palette rows in languages.js set.
    for (theme, colour) in [("wt-dark", "#85e89d"), ("wt-light", "#22863a")] {
        let css = await page.evalString("""
            (function () {
              monaco.editor.setTheme(\(jsonArgument(theme)));
              return Array.prototype.map.call(document.querySelectorAll('style'), function (s) {
                return s.textContent.indexOf('.mtk') >= 0 ? s.textContent : '';
              }).join('').toLowerCase();
            })()
            """) ?? ""
        check("themes: \(theme) is defined (its diff colour \(colour) is in the token colours)",
              css.contains(colour), css.isEmpty ? "no token colour style found" : "colour absent")
    }
}

/// TextMate highlighting (textmate.js, board #738): every language with a
/// grammar gets its tokenizer, the token classes the themes colour come
/// out where the grammars (and the Go/Python/Swift refiners) put them,
/// and both themes carry the palette.
@MainActor
func textMateChecks(_ page: Page) async {
    let languages = await page.eval("wtTextMate.languages()") as? [String] ?? []
    check("textmate: languages listed", languages.count > 40, "\(languages.count)")
    let unknown = await page.evalString("""
        (function () {
          var ids = monaco.languages.getLanguages().map(function (l) { return l.id; });
          return wtTextMate.languages().filter(function (id) { return ids.indexOf(id) < 0; }).join(",");
        })()
        """)
    check("textmate: every language id is one Monaco knows", unknown == "", "unknown: \(unknown ?? "nil")")
    let ready = await page.evalAsync("""
        var failed = [];
        for (const id of wtTextMate.languages()) {
          // A model asks Monaco for the language's tokenizer (as opening a
          // file does); monaco.editor.tokenize alone would not.
          var m = monaco.editor.createModel("", id);
          m.tokenization.forceTokenization(1);
          if (!(await wtTextMate.whenReady(id))) { failed.push(id); }
          m.dispose();
        }
        await new Promise(function (r) { setTimeout(r, 50); });
        return failed.join(",");
        """) as? String
    check("textmate: every language's grammar loads", ready == "", "failed: \(ready ?? "nil")")
    let gone = await page.evalAsync("return await wtTextMate.whenReady('plaintext');") as? Bool
    check("textmate: a language without a grammar keeps Monarch (no TextMate tokenizer)", gone == false)

    // (language, sample, [(line, needle, expected class)])
    let samples: [(String, String, [(Int, String, String)])] = [
        ("go", """
            // Package x does things.
            package x

            import (
            \t"fmt"
            \tstr "strings"
            \t"example.com/kit/v2"
            )

            type Item struct {
            \tName string
            }

            func (it *Item) Label(n int) string {
            \tfmt.Println(it.Name, str.ToUpper("a"), kit.Max, 42)
            \treturn it.Name
            }
            """, [
            (0, "// Package", "comment"), (1, "package", "keyword"), (1, "x", "namespace"),
            (4, "\"fmt\"", "string"), (5, "str", "namespace"),
            (9, "Item", "type"), (10, "Name", "property"), (10, "string", "keyword"),
            (13, "func", "keyword"), (13, "it", "parameter"), (13, "Label", "function"), (13, "n int", "parameter"),
            (14, "fmt", "namespace"), (14, "Println", "function"), (14, "Name", "property"),
            (14, "str", "namespace"), (14, "kit", "namespace"), (14, "42", "number"),
            (15, "return", "keyword")
        ]),
        ("swift", "import SwiftUI\n/// Doc.\n@MainActor\nstruct Row: View {\n    let item: Item\n    func f(for x: Int) -> Int { g(at: x) }\n}\n", [
            (0, "SwiftUI", "namespace"), (1, "/// Doc.", "comment.doc"), (2, "MainActor", "annotation"),
            (3, "struct", "keyword"), (3, "Row", "type"), (3, "View", "type"), (4, "Item", "type"),
            (5, "f(", "function"), (5, "at", "parameter")
        ]),
        ("typescript", "import * as path from \"path\";\nexport function load(dir: string): number {\n  return this.items.size + 1;\n}\n", [
            (0, "import", "keyword"), (0, "\"path\"", "string"), (1, "load", "function"), (1, "dir", "parameter"),
            (1, "string", "keyword"), (2, "this", "variable.language"), (2, "items", "property"), (2, "1", "number")
        ]),
        ("typescriptreact", "const a = <div className=\"x\">{v}</div>;\n", [
            (0, "div", "tag"), (0, "className", "attribute.name"), (0, "\"x\"", "string")
        ]),
        ("python", "import json as j\n@dataclass\nclass P:\n    def f(self, n):\n        return j.dumps(self.n)\n", [
            (0, "json", "namespace"), (1, "dataclass", "annotation"), (2, "P", "type"), (3, "f(", "function"),
            (3, "n", "parameter"), (4, "j", "namespace"), (4, "dumps", "function"), (4, "n)", "property")
        ]),
        ("json", "{\"name\": \"x\", \"n\": 1, \"ok\": true}\n", [
            (0, "\"name\"", "property.string"), (0, "\"x\"", "string"), (0, "1", "number"), (0, "true", "constant.language")
        ]),
        ("yaml", "name: build\ncount: 3 # c\n", [(0, "name", "property.string"), (0, "build", "string"), (1, "3", "number"), (1, "# c", "comment")]),
        ("markdown", "# Title\n\n```go\nfunc main() {}\n```\n", [(0, "# Title", "markup.heading"), (3, "func", "keyword"), (3, "main", "function")]),
        // Code inside a string is code; its braces are delimiters.
        ("typescript", "const s = `a${f(x[0])}`;\n", [
            (0, "`a", "string"), (0, "${", "delimiter.embedded"), (0, "f(", "function"), (0, "(x", "embedded"), (0, "`;", "string")
        ]),
        // Imports the grammar's keyword starts, not words in strings and comments.
        ("python", "\"\"\"\nimport foo\n\"\"\"\nfoo.bar()\nimport os, sys  # see docs, also\nalso.x\nfrom pkg import mod\n", [
            (1, "foo", "string"), (3, "foo", ""), (4, "sys", "namespace"), (4, "also", "comment"), (5, "also", ""),
            (6, "pkg", "namespace")
        ]),
        ("swift", "let s = \"\"\"\nimport Foo\n\"\"\"\n", [(1, "Foo", "string")]),
        // Go package names: the path's last element without decorations; an
        // alias or a blank import binds its own name or none.
        ("go", "package x\n\nimport (\n\t\"gopkg.in/yaml.v3\"\n\t\"example.com/go-foo\"\n\t_ \"embed\"\n\tstr \"strings\"\n)\n\nvar _ = yaml.A + foo.B + embed.C + strings.D + str.E\n", [
            (9, "yaml", "namespace"), (9, "foo", "namespace"), (9, "embed", "variable"), (9, "strings", "variable"),
            (9, "str.", "namespace")
        ])
    ]
    for (language, sample, needles) in samples {
        let array = needles.map { "[\($0.0), \(jsonArgument($0.1))]" }.joined(separator: ", ")
        let got = await page.eval("__h.tokens(\(jsonArgument(sample)), \(jsonArgument(language)), [\(array)])") as? [String] ?? []
        for (index, needle) in needles.enumerated() {
            let actual = index < got.count ? got[index] : "<missing>"
            check("textmate \(language): line \(needle.0) \"\(needle.1)\" → \(needle.2)", actual == needle.2,
                  "got \(actual.isEmpty ? "(plain)" : actual)")
        }
    }

    // Standard token types, which bracket matching and colours go by:
    // brackets in a template expression are code, brackets in a JSON key
    // are string.
    let brackets = await page.evalAsync("""
        function match(text, lang, col) {
          var m = monaco.editor.createModel(text, lang);
          m.tokenization.forceTokenization(1);
          var hit = m.bracketPairs.matchBracket({ lineNumber: 1, column: col });
          m.dispose();
          return hit ? "pair" : "none";
        }
        return [match("const s = `a${f(x[0])}`;", "typescript", 16), match("{\\"k[]\\": 1}", "json", 4),
          match("var s = \\"[]\\"", "go", 10), match("let s = format!(\\"{}\\", a);", "rust", 18),
          match("const a = <div>{f(x)}</div>;", "typescriptreact", 18), match("s = \\"#{f(x[0])}\\"", "ruby", 9),
          match("let s = \\"\\\\(f(x[0]))\\"", "swift", 13), match("x = \\"${var.l[0]}\\"", "hcl", 13),
          match("x = \\"${f(\\"(\\")}\\"", "hcl", 11), match("const s = `${f(\\"(\\")}`;", "typescript", 17)].join(",");
        """) as? String
    check("textmate: brackets in template expressions and interpolations pair; in a JSON key or a string they do not",
          brackets == "pair,none,none,none,pair,pair,pair,pair,none,none", "\(brackets ?? "nil")")
    // .tsx takes TypeScript's language configuration (its word pattern keeps `$`).
    let tsxWord = await page.evalAsync("""
        var m = monaco.editor.createModel("const $a = 1;", "typescriptreact");
        await new Promise(function (r) { setTimeout(r, 100); });
        var w = m.getWordAtPosition({ lineNumber: 1, column: 8 });
        m.dispose();
        return w ? w.word : "";
        """) as? String
    check("textmate: .tsx borrows TypeScript's language configuration", tsxWord == "$a", "\(tsxWord ?? "nil")")

    // An edited import re-tokenizes the lines below it (the imported names
    // ride in the line state).
    let retokenized = await page.evalAsync("""
        var m = monaco.editor.createModel("package x\\nimport \\"fmt\\"\\nvar _ = fmt.X\\n", "go");
        function colours() {
          m.tokenization.forceTokenization(3);
          var t = m.tokenization.getLineTokens(3), out = [];
          for (var i = 0; i < t.getCount(); i++) { out.push(t.getForeground(i)); }
          return out.join(",");
        }
        var before = colours();
        m.applyEdits([{ range: new monaco.Range(2, 9, 2, 12), text: "log" }]);
        var after = colours();
        m.dispose();
        return before + " | " + after;
        """) as? String ?? ""
    let halves = retokenized.components(separatedBy: " | ")
    check("textmate go: an edited import re-colours the lines below it (the names ride in the line state)",
          halves.count == 2 && !halves[0].isEmpty && halves[0] != halves[1], retokenized)

    for (theme, colour) in [("wt-dark", "#16baac"), ("wt-light", "#a65e00")] {
        let css = await page.evalString("""
            (function () {
              monaco.editor.setTheme(\(jsonArgument(theme)));
              return Array.prototype.map.call(document.querySelectorAll('style'), function (s) {
                return s.textContent.indexOf('.mtk') >= 0 ? s.textContent : '';
              }).join('').toLowerCase();
            })()
            """) ?? ""
        check("themes: \(theme) carries the TextMate palette (type colour \(colour))", css.contains(colour), "colour absent")
    }
    _ = await page.evalString("(function () { monaco.editor.setTheme(window.matchMedia('(prefers-color-scheme: dark)').matches ? 'wt-dark' : 'wt-light'); return ''; })()")
}

/// Go to definition, the cursor stream and the §10 chords (spec §8.2,
/// §8.5, §10): ⌘-click and `definitionAtCursor` post `definition`, its busy
/// underline clears on `definitionDone` of the latest request only, ⌘-hover
/// underlines the word, `cursor` is throttled to 10 a second, `reveal`
/// counts columns in UTF-16 past an emoji, and Monaco keeps none of the
/// chords the app's menu owns.
@MainActor
func navigationChecks(_ page: Page) async {
    // The §10 chords: Monaco's own bindings for them are removed (ruling R28),
    // so a keystroke in the editor reaches the app's menu. ⌃⌘R is "Run
    // Automation…" (automations spec §12.7), which Monaco never bound.
    let bindings = await page.eval("__h.keybindings()") as? [String] ?? []
    check("keybindings: the probe reads Monaco's bindings", bindings.count > 100 && bindings.contains("cmd+f\tactions.find"),
          "\(bindings.count) bindings")
    let chords = ["shift+cmd+o", "shift+cmd+f", "ctrl+cmd+j", "shift+cmd+u", "ctrl+6", "ctrl+cmd+left",
                  "ctrl+cmd+right", "cmd+i", "alt+cmd+enter", "ctrl+cmd+r"]
    for chord in chords {
        let owners = bindings.filter { $0.hasPrefix(chord + "\t") }.map { String($0.dropFirst(chord.count + 1)) }
        check("keybindings: Monaco binds nothing to \(chord)", owners.isEmpty, "still bound to \(owners)")
    }
    for kept in ["cmd+f\tactions.find", "cmd+z\tundo"] {
        check("keybindings: \(kept.replacingOccurrences(of: "\t", with: " → ")) stays", bindings.contains(kept))
    }

    let source = "func target() {}\nlet x = target()\n\n"
    await page.call("wt.show", ["id": "n", "path": "nav.swift", "text": source, "rev": 1])
    page.definitions.removeAll()

    // ⌘-click on a word
    _ = await page.eval("__h.click(2, 11, true)")
    let clicked = await wait(2) { !page.definitions.isEmpty }
    let first = page.definitions.first
    check("⌘-click: posts definition {req, id, word, line, col}",
          clicked && first?.id == "n" && first?.word == "target" && first?.line == 2 && first?.col == 11,
          "\(page.definitions)")
    check("⌘-click: the word gets the busy underline",
          await page.eval("__h.decorations('wt-def-busy')") as? [String] == ["2:9-15"])
    _ = await page.eval("__h.click(2, 3, false)")
    await pause(0.1)
    check("a plain click posts nothing", page.definitions.count == 1, "\(page.definitions)")
    _ = await page.eval("__h.click(3, 1, true)")
    await pause(0.1)
    check("⌘-click off any word posts nothing", page.definitions.count == 1, "\(page.definitions)")

    // ⌃⌘J from the menu: the word at the cursor
    await page.call("wt.reveal", ["id": "n", "line": 1, "col": 7])
    let asked = await page.eval("wt.definitionAtCursor()") as? Bool
    let second = page.definitions.last
    check("definitionAtCursor: posts the word at the cursor with the next req",
          asked == true && page.definitions.count == 2 && second?.word == "target" && second?.line == 1 && second?.col == 7
              && second.map { $0.req > first?.req ?? .max } == true,
          "\(page.definitions)")
    check("definitionAtCursor: the busy underline moves to the newer word",
          await page.eval("__h.decorations('wt-def-busy')") as? [String] == ["1:6-12"])
    // The cursor just after the name still names it, with that column (the
    // heuristic leaves out the occurrence whose span holds it, ends included).
    await page.call("wt.reveal", ["id": "n", "line": 1, "col": 12])
    let atEnd = await page.eval("wt.definitionAtCursor()") as? Bool
    let third = page.definitions.last
    check("definitionAtCursor: the cursor right after the name asks for it, with the cursor column",
          atEnd == true && page.definitions.count == 3 && third?.word == "target" && third?.col == 12, "\(page.definitions)")
    await page.call("wt.reveal", ["id": "n", "line": 3, "col": 1])
    let noWord = await page.eval("wt.definitionAtCursor()") as? Bool
    check("definitionAtCursor: no word at the cursor posts nothing and says so",
          noWord == false && page.definitions.count == 3, "\(String(describing: noWord)), \(page.definitions)")

    // definitionDone: a stale reply is ignored
    await page.call("wt.definitionDone", first?.req ?? -1)
    check("definitionDone: a reply for an older req leaves the underline",
          await page.eval("__h.decorations('wt-def-busy')") as? [String] == ["1:6-12"])
    await page.call("wt.definitionDone", second?.req ?? -1)
    check("definitionDone: an older req than the latest still leaves it",
          await page.eval("__h.decorations('wt-def-busy')") as? [String] == ["1:6-12"])
    await page.call("wt.definitionDone", third?.req ?? -1)
    check("definitionDone: the latest req clears the underline",
          await page.eval("__h.decorations('wt-def-busy')") as? [String] == [])

    // ⌘-hover
    _ = await page.eval("__h.hover(2, 11, true)")
    check("⌘-hover: underlines the word under the mouse",
          await page.eval("__h.decorations('wt-def-link')") as? [String] == ["2:9-15"])
    _ = await page.eval("__h.hover(2, 11, false)")
    check("hover without ⌘: no underline", await page.eval("__h.decorations('wt-def-link')") as? [String] == [])

    // reveal past an emoji: columns are UTF-16 (the CLI's convention)
    let emoji = "let s = \"\u{1F600}\u{1F600}\"; func name() {}\n"
    await page.call("wt.show", ["id": "e", "path": "emoji.swift", "text": emoji, "rev": 1])
    let nameCol = (emoji.components(separatedBy: "name").first?.utf16.count ?? 0) + 1
    await page.call("wt.reveal", ["id": "e", "line": 1, "col": nameCol])
    let emojiCursor = await page.evalString("__h.cursor()")
    let emojiWord = await page.evalString("__h.wordAtCursor()")
    check("reveal past an emoji: the cursor is on the name", emojiCursor == "1:\(nameCol)" && emojiWord == "name",
          "\(emojiCursor ?? "") \(emojiWord ?? "") at col \(nameCol)")

    // cursor, at most 10 a second, the last position always sent
    await pause(0.3)
    page.cursors.removeAll()
    _ = await page.eval("""
        (function () {
          var e = monaco.editor.getEditors()[0];
          for (var i = 1; i <= 30; i++) { e.setPosition({ lineNumber: 1, column: i }); }
          return true;
        })()
        """)
    check("cursor: a burst sends the first move at once", page.cursors.count == 1 && page.cursors.first?.col == 1,
          "\(page.cursors)")
    await pause(0.35)
    check("cursor: a burst is throttled, its last position sent",
          page.cursors.count == 2 && page.cursors.last == CursorMessage(id: "e", line: 1, col: 30), "\(page.cursors)")
    // Steady moves driven from here (the page's own timers are throttled in
    // a web view outside any window).
    page.cursors.removeAll()
    let started = Date()
    var lastCol = 0
    for step in 1...60 {
        lastCol = 1 + step % 20
        _ = await page.eval("monaco.editor.getEditors()[0].setPosition({ lineNumber: 1, column: \(lastCol) }); true")
        await pause(0.01)
    }
    let span = Int(Date().timeIntervalSince(started) * 1000)
    // Room for the trailing message even if the page's timer is throttled.
    await pause(1.2)
    let allowed = span / 100 + 2
    check("cursor: steady moves send at most one message per 100 ms, the last position last",
          page.cursors.count >= 2 && page.cursors.count <= allowed && page.cursors.last?.col == lastCol,
          "\(page.cursors.count) messages over \(span) ms (allowed \(allowed)), last \(String(describing: page.cursors.last)) vs col \(lastCol)")
    // A tab switch: the first cursor message names the file now shown, so
    // the jump bar and the Back history see the new file at once.
    await pause(0.35)
    page.cursors.removeAll()
    await page.call("wt.show", ["id": "n", "path": "nav.swift", "text": source, "rev": 1])
    let switched = await wait(2) { !page.cursors.isEmpty }
    check("cursor: the first message after a tab switch carries the new file's id",
          switched && page.cursors.first?.id == "n", "\(page.cursors)")
    await page.call("wt.close", "n")
    await page.call("wt.close", "e")
    page.cursors.removeAll()
}

/// Usages (spec §8.3): ⇧⌘U asks `usagesAtCursor`, the editor's context
/// menu runs "Show All Usages"; both post `usages` for the word at the
/// cursor, and nothing without a word.
@MainActor
func usagesChecks(_ page: Page) async {
    let source = "func target() {}\nlet x = target()\n\n"
    await page.call("wt.show", ["id": "u", "path": "usages.swift", "text": source, "rev": 1])
    page.usages.removeAll()

    await page.call("wt.reveal", ["id": "u", "line": 2, "col": 11])
    let asked = await page.eval("wt.usagesAtCursor()") as? Bool
    check("usagesAtCursor: posts usages {id, word, line, col} for the word at the cursor",
          asked == true && page.usages == [UsagesMessage(id: "u", word: "target", line: 2, col: 11)], "\(page.usages)")
    await page.call("wt.reveal", ["id": "u", "line": 3, "col": 1])
    let noWord = await page.eval("wt.usagesAtCursor()") as? Bool
    check("usagesAtCursor: no word at the cursor posts nothing and says so",
          noWord == false && page.usages.count == 1, "\(String(describing: noWord)), \(page.usages)")

    // The context menu's entry: an editor action in the navigation group.
    let label = await page.evalString("""
        (function () {
          var a = monaco.editor.getEditors()[0].getAction("wt.showUsages");
          return a ? a.label : "";
        })()
        """)
    check("context menu: the editor has a Show All Usages action", label == "Show All Usages", label ?? "")
    await page.call("wt.reveal", ["id": "u", "line": 1, "col": 7])
    _ = await page.eval("monaco.editor.getEditors()[0].getAction('wt.showUsages').run(); true")
    let posted = await wait(2) { page.usages.count == 2 }
    check("context menu: Show All Usages posts usages for the word at the cursor",
          posted && page.usages.last == UsagesMessage(id: "u", word: "target", line: 1, col: 7), "\(page.usages)")
    await page.call("wt.close", "u")
    page.usages.removeAll()
}

/// Code questions (spec §9.2, §8.5): `selection` (cut at 20 KB) and
/// `scroll` feed the ✦ button, ⌘I and the context menu's "Ask AI" post
/// `askAI` after the current selection, `selectionRect` anchors the
/// popover, `proposeEdit`/`clearProposal` draw and remove the inline diff,
/// and `applyEdit` is one undoable edit followed by the usual `text`
/// message — refused when the range no longer holds the question's text.
@MainActor
func questionChecks(_ page: Page) async {
    let source = "func target() {}\nlet x = target()\nprint(x)\n"
    await page.call("wt.show", ["id": "q", "path": "question.swift", "text": source, "rev": 1])
    await pause(0.3)
    page.selections.removeAll()
    page.texts.removeAll()

    // selection
    _ = await page.eval("__h.select(2, 9, 2, 17)")
    let selected = await wait(2) { page.selections.last?.text == "target()" }
    check("selection: posts {id, text, truncated, range} for the selection",
          selected && page.selections.last == SelectionMessage(id: "q", text: "target()", truncated: false, range: [2, 9, 2, 17]),
          "\(page.selections)")
    await pause(0.3)
    _ = await page.eval("__h.select(3, 3, 3, 3)")
    let caret = await wait(2) { page.selections.last?.text == "" }
    check("selection: a caret posts empty text", caret && page.selections.last?.range == [3, 3, 3, 3], "\(page.selections)")

    // ≤ 20 KB
    let big = String(repeating: "abcdefghij", count: 2_100) + "\n"
    await page.call("wt.show", ["id": "big", "path": "big.txt", "text": big, "rev": 1])
    await pause(0.3)
    _ = await page.eval("__h.select(1, 1, 1, 21001)")
    let cut = await wait(2) { page.selections.last?.id == "big" && page.selections.last?.truncated == true }
    check("selection: text over 20 KB is cut and marked truncated",
          cut && page.selections.last?.text.utf16.count == 20_480 && page.selections.last?.range == [1, 1, 1, 21001],
          page.selections.last.map { "\($0.text.utf16.count) \($0.truncated) \($0.range)" } ?? "none")
    await page.call("wt.close", "big")

    // scroll
    let tall = (1...200).map { "line \($0)" }.joined(separator: "\n")
    await page.call("wt.show", ["id": "tall", "path": "tall.txt", "text": tall, "rev": 1])
    await pause(0.3)
    page.scrolls.removeAll()
    _ = await page.eval("monaco.editor.getEditors()[0].setScrollTop(400); true")
    let scrolled = await wait(2) { page.scrolls.last == "tall" }
    check("scroll: posts scroll {id}", scrolled, "\(page.scrolls)")
    await page.call("wt.close", "tall")
    await page.call("wt.show", ["id": "q", "path": "question.swift", "text": source, "rev": 1])
    await pause(0.3)

    // ⌘I and the context menu
    _ = await page.eval("__h.select(2, 9, 2, 17)")
    await pause(0.3)
    page.selections.removeAll()
    page.askAIs.removeAll()
    let consumed = await page.eval("__h.cmdI()") as? Bool
    let asked = await wait(2) { page.askAIs == ["q"] }
    check("⌘I: posts askAI {id} and consumes the keystroke", asked && consumed == true,
          "\(page.askAIs), consumed \(String(describing: consumed))")
    check("⌘I: the current selection is posted first",
          page.selections.last == SelectionMessage(id: "q", text: "target()", truncated: false, range: [2, 9, 2, 17]),
          "\(page.selections)")
    let label = await page.evalString(
        "(function () { var a = monaco.editor.getEditors()[0].getAction('wt.askAI'); return a ? a.label : ''; })()"
    )
    check("context menu: the editor has an Ask AI action", label == "Ask AI", label ?? "")
    _ = await page.eval("monaco.editor.getEditors()[0].getAction('wt.askAI').run(); true")
    let fromMenu = await wait(2) { page.askAIs.count == 2 }
    check("context menu: Ask AI posts askAI", fromMenu && page.askAIs.last == "q", "\(page.askAIs)")
    let fromSwift = await page.eval("wt.askAI()") as? Bool
    check("askAI(): posts askAI for the file on screen", fromSwift == true && page.askAIs.count == 3, "\(page.askAIs)")

    // selectionRect
    let rect = await page.eval("wt.selectionRect()") as? [String: Any]
    let width = (rect?["w"] as? NSNumber)?.doubleValue ?? 0
    let height = (rect?["h"] as? NSNumber)?.doubleValue ?? 0
    check("selectionRect: a box with a size for the selection", width > 10 && height > 5, "\(String(describing: rect))")
    _ = await page.eval("__h.select(1, 1, 3, 4)")
    let multi = await page.eval("wt.selectionRect()") as? [String: Any]
    let multiHeight = (multi?["h"] as? NSNumber)?.doubleValue ?? 0
    check("selectionRect: a selection over three lines is three lines tall", multiHeight >= height * 2.5,
          "\(String(describing: multi)) vs one line \(height)")
    await page.call("wt.show", NSNull())
    check("selectionRect: no file on screen → null", await page.eval("wt.selectionRect() === null") as? Bool == true)
    check("askAI(): no file on screen → false", await page.eval("wt.askAI()") as? Bool == false)
    await page.call("wt.show", ["id": "q", "path": "question.swift", "text": source, "rev": 1])
    await pause(0.3)

    // proposeEdit / clearProposal
    let range: [String: Int] = ["startLine": 2, "startCol": 9, "endLine": 2, "endCol": 17]
    let proposed = await page.eval("wt.proposeEdit(\(jsonArgument(["id": "q", "range": range, "text": "target(1)"])))") as? Bool
    let struck = await page.eval("__h.decorations('wt-proposal-old')") as? [String]
    check("proposeEdit: strikes the range through", proposed == true && struck == ["2:9-17"], "\(String(describing: struck))")
    let zones = await page.eval("__h.proposalZones()") as? [String] ?? []
    check("proposeEdit: shows the new text under it", zones == ["target(1)"], "\(zones)")
    let unknown = await page.eval("wt.proposeEdit(\(jsonArgument(["id": "nope", "range": range, "text": "x"])))") as? Bool
    check("proposeEdit: an unknown id → false", unknown == false)
    await page.call("wt.proposeEdit", ["id": "q", "range": range, "text": "target(2)"])
    let replacedStrike = await page.eval("__h.decorations('wt-proposal-old')") as? [String]
    let replacedZones = await page.eval("__h.proposalZones()") as? [String]
    check("proposeEdit: a newer proposal replaces the older",
          replacedStrike == ["2:9-17"] && replacedZones == ["target(2)"],
          "\(String(describing: replacedStrike)) \(String(describing: replacedZones))")
    // A tab switch takes the zone with it and brings it back.
    await page.call("wt.show", ["id": "other", "path": "other.swift", "text": "x\n", "rev": 1])
    let awayZones = await page.eval("__h.proposalZones()") as? [String]
    await page.call("wt.show", ["id": "q", "path": "question.swift", "text": source, "rev": 1])
    let backZones = await page.eval("__h.proposalZones()") as? [String]
    check("proposeEdit: the diff leaves with its file and comes back with it",
          awayZones == [] && backZones == ["target(2)"], "\(String(describing: awayZones)) \(String(describing: backZones))")
    await page.call("wt.close", "other")
    await page.call("wt.clearProposal", "q")
    let clearedStrike = await page.eval("__h.decorations('wt-proposal-old')") as? [String]
    let clearedZones = await page.eval("__h.proposalZones()") as? [String]
    check("clearProposal: the diff goes", clearedStrike == [] && clearedZones == [],
          "\(String(describing: clearedStrike)) \(String(describing: clearedZones))")

    // applyEdit
    await page.call("wt.proposeEdit", ["id": "q", "range": range, "text": "target(3)"])
    page.texts.removeAll()
    let stale = await page.evalString(
        "wt.applyEdit(\(jsonArgument(["id": "q", "range": range, "text": "target(3)", "expected": "other()"])))")
    let staleValue = await page.evalString("__h.value('q')")
    check("applyEdit: refused (changed) when the range no longer holds the question's text",
          stale == "changed" && staleValue == source, stale ?? "nil")
    let missing = await page.evalString(
        "wt.applyEdit(\(jsonArgument(["id": "nope", "range": range, "text": "x", "expected": ""])))")
    check("applyEdit: a file not open → missing", missing == "missing", missing ?? "nil")
    let outside: [String: Int] = ["startLine": 9, "startCol": 1, "endLine": 9, "endCol": 1]
    let outsideResult = await page.evalString(
        "wt.applyEdit(\(jsonArgument(["id": "q", "range": outside, "text": "x", "expected": ""])))")
    check("applyEdit: a range outside the file is refused", outsideResult == "changed", outsideResult ?? "nil")
    let applied = await page.evalString(
        "wt.applyEdit(\(jsonArgument(["id": "q", "range": range, "text": "target(3)", "expected": "target()"])))")
    let changedSource = "func target() {}\nlet x = target(3)\nprint(x)\n"
    let appliedValue = await page.evalString("__h.value('q')")
    check("applyEdit: applies the change", applied == "applied" && appliedValue == changedSource, applied ?? "nil")
    let appliedStrike = await page.eval("__h.decorations('wt-proposal-old')") as? [String]
    let appliedZones = await page.eval("__h.proposalZones()") as? [String]
    check("applyEdit: the diff goes", appliedStrike == [] && appliedZones == [],
          "\(String(describing: appliedStrike)) \(String(describing: appliedZones))")
    let sentAfterApply = await wait(3) { !page.texts.isEmpty }
    check("applyEdit: then the usual text message",
          sentAfterApply && page.texts.last?.id == "q" && page.texts.last?.text == changedSource && page.texts.last?.now == false,
          "\(page.texts)")
    _ = await page.eval("__h.undo('q')")
    check("applyEdit: one undo takes the whole change back", await page.evalString("__h.value('q')") == source)
    // A CRLF file: the question's text (CRLF from the page, or LF after a
    // suggestion was applied) matches either way.
    await page.call("wt.show", ["id": "crlf", "path": "win.swift", "text": "a()\r\nb()\r\nc()\r\n", "rev": 1])
    let twoLines: [String: Int] = ["startLine": 1, "startCol": 1, "endLine": 2, "endCol": 4]
    let crlf = await page.evalString(
        "wt.applyEdit(\(jsonArgument(["id": "crlf", "range": twoLines, "text": "x()\ny()", "expected": "a()\nb()"])))")
    let crlfValue = await page.evalString("__h.value('crlf')")
    check("applyEdit: a CRLF file matches the question's text whatever its line breaks",
          crlf == "applied" && crlfValue == "x()\r\ny()\r\nc()\r\n", "\(crlf ?? "nil") \(crlfValue ?? "nil")")
    await page.call("wt.close", "crlf")
    await page.call("wt.close", "q")
    await pause(0.5)
    page.texts.removeAll()
    page.selections.removeAll()
    page.scrolls.removeAll()
    page.askAIs.removeAll()
}

/// setReadOnly (the automation recipe editor's confirmation sheet).
@MainActor
func readOnlyChecks(_ page: Page) async {
    check("setReadOnly: off by default", await page.eval("__h.readOnly()") as? Bool == false)
    await page.call("wt.setReadOnly", true)
    check("setReadOnly(true): the editor is read-only", await page.eval("__h.readOnly()") as? Bool == true)
    await page.call("wt.show", ["id": "ro", "path": "digest.md", "text": "---\nname: Digest\n---\n", "rev": 1])
    check("setReadOnly: show still puts the file on screen", await page.evalString("__h.onScreen()") == "ro")
    check("setReadOnly: a .md path is Markdown", await page.evalString("__h.lang('ro')") == "markdown")
    await page.call("wt.setReadOnly", false)
    check("setReadOnly(false): editable again", await page.eval("__h.readOnly()") as? Bool == false)
    await page.call("wt.close", "ro")
    await pause(0.5)
    page.texts.removeAll()
}

/// The page says when its focus is where dictation can type (dictation.js),
/// over the real Monaco: its input's class, model and read-only option.
@MainActor
func dictationChecks(_ page: Page) async {
    // A focus event needs a first responder; the harness has no window on
    // screen, so the element is told of the focus it got or lost.
    let focus = "monaco.editor.getEditors()[0].focus(); document.activeElement.dispatchEvent(new Event('focus')); 0"
    let blur = "__h.focused = document.activeElement; __h.focused.blur(); __h.focused.dispatchEvent(new Event('blur')); 0"
    func reports(_ name: String, _ expected: [Bool], after step: () async -> Void) async {
        page.editable.removeAll()
        await step()
        // A turn of the page: whatever it posts in this step is on its way.
        _ = await page.evalAsync("await new Promise(function (done) { setTimeout(done, 0); }); return 0;")
        _ = await wait(2) { page.editable.count >= expected.count }
        check("dictation: \(name)", page.editable == expected, "\(page.editable)")
    }
    _ = await page.eval(blur)
    await reports("focus in the editor is on", [true]) {
        await page.call("wt.show", ["id": "dict", "path": "note.md", "text": "note\n", "rev": 1])
        _ = await page.eval(focus)
    }
    await reports("read-only while focused is off", [false]) { await page.call("wt.setReadOnly", true) }
    await reports("editable again is on", [true]) { await page.call("wt.setReadOnly", false) }
    await reports("blur is off", [false]) { _ = await page.eval(blur) }
    await reports("focus is on again", [true]) { _ = await page.eval(focus) }
    await reports("a closed file is off", [false]) { await page.call("wt.close", "dict") }
}

/// The Changes pane's diff page (CodeEditorWeb/diff.html), driven the way
/// MonacoDiffView.Coordinator drives it: `wt.showDiff`, `wt.setComments`,
/// the Comment action's post. Comment text must land as text, never HTML.
@MainActor
func diffPageChecks(root: URL) async {
    let page = Page(root: root)
    page.load("diff.html")
    let loaded = await wait(30) { page.ready || page.loadError != nil || !page.errors.isEmpty }
    check("diff page: posts ready with no error", loaded && page.ready && page.errors.isEmpty,
          page.loadError ?? page.errors.joined(separator: "; "))
    guard page.ready else { return }
    let comment: [String: Any] = ["id": 1, "startLine": 2, "endLine": 2, "body": "<b>bold?</b>", "status": "draft", "reply": ""]
    await page.call("wt.showDiff", [
        "path": "main.go", "original": "package main\n\nfunc a() {}\n", "modified": "package main\n\nfunc b() {}\n",
        "inline": false, "comments": [comment],
    ] as [String: Any])
    await pause(0.3)
    let sides = await page.eval(
        "(function () { var m = monaco.editor.getDiffEditors()[0].getModel();"
            + " return [m.original.getLanguageId(), m.modified.getValue()]; })()"
    ) as? [String]
    check("showDiff: both sides, the language from the path",
          sides == ["go", "package main\n\nfunc b() {}\n"], "\(String(describing: sides))")
    let diffTextMate = await page.evalAsync("return await wtTextMate.whenReady('go');") as? Bool
    check("diff page: Go is highlighted with its TextMate grammar", diffTextMate == true, "\(String(describing: diffTextMate))")
    let zone = await page.eval(
        "(function () { var n = document.querySelector('.wt-comment');"
            + " return n ? [n.textContent, n.querySelectorAll('b').length] : null; })()"
    ) as? [Any]
    check("showDiff: the comment shows as text, not HTML",
          zone?.first as? String == "<b>bold?</b>" && zone?.last as? Int == 0, "\(String(describing: zone))")
    await page.call("wt.setComments", [Any]())
    let left = await page.evalInt("document.querySelectorAll('.wt-comment').length")
    check("setComments: an empty list clears the comments", left == 0, "\(String(describing: left))")
    _ = await page.eval(
        "(function () { var e = monaco.editor.getDiffEditors()[0].getModifiedEditor();"
            + " e.setSelection(new monaco.Range(1, 1, 3, 4)); e.getAction('wt.comment').run(); return true; })()"
    )
    let posted = await wait(3) { !page.comments.isEmpty }
    let first = page.comments.first
    check("Comment: posts the selection's lines and side",
          posted && first?["startLine"] as? Int == 1 && first?["endLine"] as? Int == 3 && first?["side"] as? String == "new",
          "\(page.comments)")
    _ = await page.eval(
        "(function () { var d = monaco.editor.getDiffEditors()[0];"
            + " var e = d.getOriginalEditor(); e.setSelection(new monaco.Range(1, 1, 2, 1)); e.getAction('wt.ask').run();"
            + " return true; })()"
    )
    let asked = await wait(3) { !page.asks.isEmpty }
    let ask = page.asks.first
    check("Ask agent: posts the selection's lines and side (a selection ending at column 1 leaves that line out)",
          asked && ask?["startLine"] as? Int == 1 && ask?["endLine"] as? Int == 1 && ask?["side"] as? String == "old",
          "\(page.asks)")
    await diffNotesAndHunksChecks(page)
    await diffFoldChecks(page)
    await diffNavigationChecks(page)
    check("diff page: no error posted during the run", page.errors.isEmpty, page.errors.joined(separator: "; "))
}

/// Go to definition and Usages on the diff's new side (board #960): ⌘-click
/// and `definitionAtCursor` post `definition` with the shown path as id,
/// `definitionDone` clears the busy underline of the latest req only, the
/// context menu's Show All Usages and `usagesAtCursor` post `usages`; the
/// old side posts nothing.
@MainActor
func diffNavigationChecks(_ page: Page) async {
    _ = await page.eval(helpers)
    await page.call("wt.showDiff", [
        "path": "apps/web/nav.go", "original": "func target() {}\nvar y = 1\n", "modified": "func target() {}\nvar x = target()\n\n",
        "inline": false, "fullFile": true, "comments": [Any](),
    ] as [String: Any])
    await pause(0.3)
    page.definitions.removeAll()
    page.usages.removeAll()
    // Side by side at the harness's 800 px (Monaco goes inline below 900 px).
    _ = await page.eval("monaco.editor.getDiffEditors()[0].updateOptions({ useInlineViewWhenSpaceIsLimited: false }); true")
    await pause(0.2)
    // Hovered before any click: after the harness's synthetic click, its
    // mousemove no longer reaches the editor's onMouseMove.
    _ = await page.eval("__h.target = monaco.editor.getDiffEditors()[0].getModifiedEditor(); true")
    _ = await page.eval("__h.hover(2, 11, true)")
    let hovered = await page.eval("__h.decorations('wt-def-link')") as? [String]
    check("diff: ⌘-hover underlines the word", hovered == ["2:9-15"], "\(String(describing: hovered))")
    _ = await page.eval("__h.hover(2, 11, false)")
    check("diff: hover without ⌘ leaves no underline", await page.eval("__h.decorations('wt-def-link')") as? [String] == [])
    _ = await page.eval("__h.target = monaco.editor.getDiffEditors()[0].getOriginalEditor(); true")
    _ = await page.eval("__h.click(1, 7, true)")
    await pause(0.2)
    check("diff: ⌘-click on the old side posts nothing", page.definitions.isEmpty, "\(page.definitions)")
    _ = await page.eval("__h.target = monaco.editor.getDiffEditors()[0].getModifiedEditor(); true")
    _ = await page.eval("__h.click(2, 11, true)")
    let clicked = await wait(2) { !page.definitions.isEmpty }
    let first = page.definitions.first
    check("diff: ⌘-click on the new side posts definition {req, id = path, word, line, col}",
          clicked && first?.id == "apps/web/nav.go" && first?.word == "target" && first?.line == 2 && first?.col == 11,
          "\(page.definitions)")
    check("diff: the word gets the busy underline",
          await page.eval("__h.decorations('wt-def-busy')") as? [String] == ["2:9-15"])

    _ = await page.eval("monaco.editor.getDiffEditors()[0].getModifiedEditor().setPosition({ lineNumber: 1, column: 7 }); true")
    let asked = await page.eval("wt.definitionAtCursor()") as? Bool
    let second = page.definitions.last
    check("diff: definitionAtCursor posts the word at the new side's cursor with the next req",
          asked == true && page.definitions.count == 2 && second?.line == 1 && second.map { $0.req > first?.req ?? .max } == true,
          "\(page.definitions)")
    await page.call("wt.definitionDone", first?.req ?? -1)
    check("diff: definitionDone of an older req leaves the underline",
          await page.eval("__h.decorations('wt-def-busy')") as? [String] == ["1:6-12"])
    await page.call("wt.definitionDone", second?.req ?? -1)
    check("diff: definitionDone of the latest req clears it",
          await page.eval("__h.decorations('wt-def-busy')") as? [String] == [])

    let viaMenu = await page.eval("wt.usagesAtCursor()") as? Bool
    _ = await page.eval("monaco.editor.getDiffEditors()[0].getModifiedEditor().getAction('wt.showUsages').run(); true")
    let posted = await wait(2) { page.usages.count == 2 }
    check("diff: usagesAtCursor and the Show All Usages action post usages {id, word, line, col}",
          viaMenu == true && posted && page.usages.allSatisfy { $0.id == "apps/web/nav.go" && $0.word == "target" && $0.line == 1 },
          "\(page.usages)")
    let oldAction = await page.eval("monaco.editor.getDiffEditors()[0].getOriginalEditor().getAction('wt.showUsages') === null") as? Bool
    check("diff: the old side has no Show All Usages", oldAction == true)
    _ = await page.eval("monaco.editor.getDiffEditors()[0].getModifiedEditor().setPosition({ lineNumber: 3, column: 1 }); true")
    let noWord = await page.eval("wt.definitionAtCursor()") as? Bool
    check("diff: no word at the cursor posts nothing and says so", noWord == false && page.definitions.count == 2)
    _ = await page.eval("__h.target = null; true")
}

/// `wt.setNotes` / `wt.setHunks` and the `undo` post on the loaded diff page:
/// text only, replaced by the next call, cleared by `showDiff`, a disabled
/// Undo posts nothing and carries its reason.
@MainActor
func diffNotesAndHunksChecks(_ page: Page) async {
    let hostile = "<img src=x onerror=\"window.__pwned=1\">note"
    await page.call("wt.setNotes", [["startLine": 3, "endLine": 3, "text": hostile] as [String: Any]])
    await pause(0.2)
    let note = await page.eval(
        "(function () { var n = document.querySelector('.wt-note');"
            + " return n ? [n.textContent, n.querySelectorAll('img').length, window.__pwned === undefined] : null; })()"
    ) as? [Any]
    check("setNotes: the note shows as text under an Agent note label, not as HTML",
          (note?.first as? String)?.contains(hostile) == true && (note?[1] as? Int) == 0 && (note?[2] as? Bool) == true,
          "\(String(describing: note))")
    let long = String(repeating: "This long note wraps across the pane. ", count: 22) // ~800 chars, one line
    await page.call("wt.setNotes", [["startLine": 1, "endLine": 1, "text": long] as [String: Any]])
    await pause(0.2)
    // The zone sits above line 1: line 1's top is the zone's height (read
    // from the view model; the headless page paints no frames).
    let tall = await page.eval(
        "(function () { var e = monaco.editor.getDiffEditors()[0].getModifiedEditor();"
            + " return [e.getTopForLineNumber(1), e.getOption(monaco.editor.EditorOption.lineHeight)]; })()"
    ) as? [Int]
    check("setNotes: a long one-line note gets a zone tall enough to show it (> 2 lines)",
          tall.map { $0.count == 2 && $0[0] > 2 * $0[1] } ?? false, "\(String(describing: tall))")
    await page.call("wt.setNotes", [["startLine": 1, "endLine": 1, "text": "second"] as [String: Any]])
    let replaced = await page.evalInt("document.querySelectorAll('.wt-note').length")
    check("setNotes: a new set replaces the last one", replaced == 1, "\(String(describing: replaced))")
    await page.call("wt.setHunks", [
        ["id": "0123456789abcdef", "newStart": 3, "canUndo": true, "reason": ""] as [String: Any],
        ["id": "fedcba9876543210", "newStart": 1, "canUndo": false, "reason": "Round already sent"] as [String: Any],
    ])
    await pause(0.2)
    let hunks = await page.eval(
        "(function () { return Array.prototype.map.call(document.querySelectorAll('.wt-undo'),"
            + " function (b) { return [b.textContent, b.disabled, b.title]; }); })()"
    ) as? [[Any]]
    check("setHunks: an Undo button per hunk, the disabled one carries its reason",
          hunks?.count == 2 && hunks?.contains { $0[1] as? Bool == true && $0[2] as? String == "Round already sent" } == true
              && hunks?.contains { $0[1] as? Bool == false && $0[0] as? String == "Undo" } == true,
          "\(String(describing: hunks))")
    _ = await page.eval(
        "(function () { document.querySelectorAll('.wt-undo').forEach(function (b) { b.click(); }); return true; })()"
    )
    let undone = await wait(3) { !page.undos.isEmpty }
    check("Undo: only the enabled button posts, with its hunk id",
          undone && page.undos == ["0123456789abcdef"], "\(page.undos)")
    await page.call("wt.showDiff", [
        "path": "main.go", "original": "a\n", "modified": "b\n", "inline": false, "comments": [Any](),
    ] as [String: Any])
    await pause(0.2)
    let cleared = await page.evalInt("document.querySelectorAll('.wt-note, .wt-undo').length")
    check("showDiff: clears the notes and hunk zones", cleared == 0, "\(String(describing: cleared))")
}

/// Changes | Full file (board #959): unchanged runs fold, the lines a
/// comment, note or Undo zone sits on are unfolded, `wt.setFullFile` shows
/// and folds again, `wt.focus(line)` unfolds its line. Hidden lines are read
/// from the modified editor's view model (harness only).
@MainActor
func diffFoldChecks(_ page: Page) async {
    let original = (1...100).map { "line \($0)" }.joined(separator: "\n") + "\n"
    let modified = original.replacingOccurrences(of: "line 50\n", with: "line fifty\n")
    await page.call("wt.showDiff", [
        "path": "long.txt", "original": original, "modified": modified, "inline": false, "fullFile": false,
        "comments": [["id": 9, "startLine": 5, "endLine": 5, "body": "far up", "status": "draft", "reply": ""] as [String: Any]],
        "notes": [["startLine": 90, "endLine": 90, "text": "far down"] as [String: Any]],
        "hunks": [["id": "0123456789abcdef", "newStart": 47, "canUndo": true, "reason": ""] as [String: Any]],
    ] as [String: Any])
    let hiddenJS = "(function (n) { var a = monaco.editor.getDiffEditors()[0].getModifiedEditor()._getViewModel().getHiddenAreas();"
        + " return a.some(function (r) { return r.startLineNumber <= n && n <= r.endLineNumber; }); })"
    func hidden(_ line: Int) async -> Bool? { await page.eval("\(hiddenJS)(\(line))") as? Bool }
    // The diff is computed off the call: poll the view model until `line` is (un)folded.
    func settles(_ line: Int, hidden want: Bool) async -> Bool {
        let deadline = Date().addingTimeInterval(5)
        while await hidden(line) != want {
            if Date() > deadline { return false }
            await pause(0.02)
        }
        return true
    }
    let folded = await settles(25, hidden: true)
    check("Changes: an unchanged run far from the change is folded", folded)
    // Each zone's anchor line (the line it sits after) is unfolded: the
    // comment's last line 5, the Undo zone's 46, the note's 89.
    let shown = [await hidden(5), await hidden(46), await hidden(89)]
    check("Changes: the anchor lines of the comment, note and Undo zones are unfolded",
          shown.allSatisfy { $0 == false }, "\(shown)")
    await page.call("wt.setComments", [["id": 9, "startLine": 30, "endLine": 30, "body": "mid", "status": "draft", "reply": ""] as [String: Any]])
    let comment30 = await hidden(30)
    check("setComments: a new comment's folded line is unfolded", comment30 == false, "\(String(describing: comment30))")
    await page.call("wt.setFullFile", true)
    let full = await settles(25, hidden: false)
    check("setFullFile(true): nothing is folded", full)
    await page.call("wt.setFullFile", false)
    let refolded = await settles(25, hidden: true)
    let kept = await hidden(30)
    check("setFullFile(false): folds again, the comment's line stays unfolded", refolded && kept == false,
          "\(String(describing: kept))")
    await page.call("wt.focus", 20)
    let focused = await hidden(20)
    check("focus(line): a folded line is unfolded", focused == false, "\(String(describing: focused))")
}

/// Without textmate/ (a build where scripts/fetch-monaco.sh did not run),
/// a TextMate language keeps Monaco's Monarch grammar and the page posts
/// the failure once. Served from a temporary copy of the page with vs/
/// linked in and textmate/ left out.
@MainActor
func fallbackChecks(root: URL) async {
    let fm = FileManager.default
    let copy = fm.temporaryDirectory.appendingPathComponent("editor-bridge-fallback-\(UUID().uuidString)")
    defer { try? fm.removeItem(at: copy) }
    do {
        try fm.createDirectory(at: copy, withIntermediateDirectories: true)
        for name in try fm.contentsOfDirectory(atPath: root.path) where name != "textmate" && name != "vs" {
            try fm.copyItem(at: root.appendingPathComponent(name), to: copy.appendingPathComponent(name))
        }
        try fm.createSymbolicLink(at: copy.appendingPathComponent("vs"), withDestinationURL: root.appendingPathComponent("vs"))
    } catch {
        check("fallback: copy the page without textmate/", false, error.localizedDescription)
        return
    }
    let page = Page(root: copy)
    page.load()
    let loaded = await wait(30) { page.ready || page.loadError != nil }
    check("fallback: the page loads without textmate/", loaded && page.ready, page.loadError ?? "no ready")
    guard page.ready else { return }
    let result = await page.evalAsync("""
        var m = monaco.editor.createModel("package x\\nfunc f() {}\\n", "go");
        m.tokenization.forceTokenization(2);
        var textMate = await wtTextMate.whenReady("go");
        await new Promise(function (r) { setTimeout(r, 50); });
        var types = monaco.editor.tokenize("func f() {}", "go")[0].map(function (t) { return t.type; }).join(",");
        m.dispose();
        return textMate + " " + types;
        """) as? String ?? ""
    check("fallback: Go keeps Monaco's Monarch grammar", result.hasPrefix("false ") && result.contains("identifier.go"), result)
    let json = await page.evalAsync("""
        var m = monaco.editor.createModel("{\\"k\\": 1}", "json");
        m.tokenization.forceTokenization(1);
        await wtTextMate.whenReady("json");
        await new Promise(function (r) { setTimeout(r, 300); });
        var types = monaco.editor.tokenize("{\\"k\\": 1}", "json")[0].map(function (t) { return t.type; }).join(",");
        m.dispose();
        return types;
        """) as? String ?? ""
    check("fallback: JSON gets the JSON mode's own colours back", json.contains("string.key.json"), json)
    _ = await page.evalAsync("""
        var m = monaco.editor.createModel("x = 1\\n", "python");
        m.tokenization.forceTokenization(1);
        await wtTextMate.whenReady("python");
        m.dispose();
        return true;
        """)
    let engineErrors = page.errors.filter { $0.contains("TextMate engine failed to load") }
    check("fallback: the missing engine is posted once, with the remedy",
          engineErrors.count == 1 && engineErrors.first?.contains("scripts/fetch-monaco.sh") == true
              && page.errors.count == 1,
          page.errors.joined(separator: "; "))
}

// MARK: - Main

@MainActor
func run(root: URL) async -> Int32 {
    let page = Page(root: root)
    page.load()
    let loaded = await wait(30) { page.ready || page.loadError != nil || !page.errors.isEmpty }
    guard loaded, page.ready else {
        print("FAIL  page load — \(page.loadError ?? page.errors.first ?? "no ready message within 30 s")")
        return 1
    }
    check("page load: posts ready with no error", page.errors.isEmpty, "\(page.errors)")
    // Nothing of the TextMate engine loads before a file needs it.
    let early = await page.evalInt("document.querySelectorAll('script[src*=\"textmate/\"]').length")
    check("textmate: nothing loaded at startup", early == 0, "\(String(describing: early)) scripts")
    _ = await page.eval(helpers)

    await protocolChecks(page)
    await navigationChecks(page)
    await usagesChecks(page)
    await questionChecks(page)
    await detectionChecks(page)
    await tokenChecks(page)
    await textMateChecks(page)
    await readOnlyChecks(page)
    await dictationChecks(page)
    await diffPageChecks(root: root)
    await fallbackChecks(root: root)

    check("no error posted by the page during the run", page.errors.isEmpty, page.errors.joined(separator: "; "))
    print("\n\(passes) passed, \(failures) failed")
    return failures == 0 ? 0 : 1
}

guard CommandLine.arguments.count == 2 else {
    fputs("usage: editor-bridge-check <CodeEditorWeb folder>\n", stderr)
    exit(2)
}
let root = URL(fileURLWithPath: CommandLine.arguments[1], isDirectory: true)

let app = NSApplication.shared
app.setActivationPolicy(.prohibited)
// A page that stops answering must not hang the run.
DispatchQueue.main.asyncAfter(deadline: .now() + 180) {
    print("FAIL  the run did not finish within 180 s")
    exit(1)
}
Task { @MainActor in
    let code = await run(root: root)
    exit(code)
}
app.run()
