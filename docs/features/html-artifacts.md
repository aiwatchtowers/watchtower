# HTML artifacts

HTML the owner wants to look at, such as a slide deck or a visual report, renders inside the app. This note covers the chat artifact of kind `html`, the sandboxed web view it shares with the code viewer, and the rules for links and the network. A chat artifact is shown in the app only. An `.html` file in a workbench folder can also open in the browser: see [html-artifacts-file-previews.md](html-artifacts-file-previews.md).

Contracts: CHAT-04 and CHAT-05 in [inventory/chat.md](../inventory/chat.md). Artifacts in general: [chat-redesign-artifacts.md](chat-redesign-artifacts.md).

## The artifact kind

- The Go prompt's `ArtifactsContract` (`internal/chat/artifacts_contract.go`) teaches it: one complete, self-contained page, with CSS and JS inline, images as `data:` URLs and arrow keys for a deck. It asks a deck for `@media print` CSS that shows every slide, one per page.
- The shared fixture `internal/chat/artifacts_examples.md` pins one grammar for Go (`TestArtifactsContract_EmbedsTheSharedExamples`) and Swift (`ArtifactContractFixtureTests`).
- `ArtifactParser.knownKinds` has `html`. Like `code`, an html body never tracks inner ``` fences.
- The `chat_artifacts.kind` CHECK allows it (migration 00129). Export writes `.html`.

## The panel

The panel is view-only. A complete version renders in `SandboxedHTMLView`.

**While a version is written** (`ArtifactPanelModel.writing`, `ArtifactWritingState`) it is never rendered half-written.

- Over a stored version, the panel keeps that version under a "Writing vN… · size" banner. A chosen older version shows "vN is being written". The version menu is there even for one stored version (`offersVersions`).
- A first version shows a placeholder, with its source behind **Show source**. A panel opened mid-write gets the draft at once.
- The draft is tied to its reply id, so a new turn ends the old draft first.
- The panel opens while writing only in the Mac main chat (`ChatPartActions.followsLiveArtifacts`, set by `ChatThreadView`), whose panel follows the draft. Elsewhere the feed card stays disabled until the block is whole, because those viewers are snapshots. The card shows the size so far.
- The engine clips a reply's live text at `MaxMessageText` (`textCut`) until the turn ends. So the size of a cut draft reads as a floor ("{size}+"), and a pending cut reply says that the rest appears when the answer ends (`ChatMessageParts.markStillWriting`).
- `ArtifactViewer` shows a placeholder for an incomplete page. A stored version counts as complete (`ChatArtifactContent(draft:stored:)`).

**How the turn ended** is a note under the same banner (`ArtifactTurnNote`, from the reply's status):

| Reply | Note |
|---|---|
| complete | "Updated to vN", for 3 s |
| partial | "Stopped — vN holds what was written so far" |
| error over a stored version | "The answer failed before v{next} was saved — v{kept} is unchanged" |
| error of a first version | "The answer failed before {title} was saved", in place of the empty state |

The last three go when the next turn writes the key, a newer version is stored (a saved edit too) or another answer is chosen. A note is about its own answer and does not come back with it.

**Closing.** Esc with the focus inside the panel, or ✕, closes it, and it stays closed for the rest of the turn. In an edit, Esc cancels an unchanged edit, leaves a changed one alone and does nothing while saving (`escapeAction`).

**Toolbar.** Edit, Copy, Export…, **Reload**, **Open in Window**, **Present** (the window in full screen; Esc leaves it) and **Print…**. `kindActions` has nothing for `html`. Html takes no passage comments (the rendered page has no text anchor), so the Comments toggle is hidden.

**Print…** (⌘P, also on `document` artifacts) goes through `ArtifactPrinter`: an offscreen web view from `SandboxedHTMLView.makeWebView`, with the same content rules and no network, and a sheet-modal `printOperation(with:)`. The print panel's PDF menu is the PDF export. A `document` prints as `ArtifactPrint.documentPage`: escaped, with nothing that loads. **Export as Word…** reads the same page into a `.docx`; AppKit's writer flattens tables into paragraphs and lists into bullet lines (accepted).

## The content never leaves the app by itself

Nothing hands an artifact's content to a browser or any other networked app. This is deliberate: a CSP cannot stop a page from navigating itself (`location = …`, a meta refresh) and carrying its text out in the URL.

Two things act on the owner's own choice only:

- an `http` or `https` link the owner clicks opens in the default browser: the URL goes, never the page (see Links);
- the macOS print panel's PDF menu (Save as PDF, Open in Preview, Send in Mail, Messages, network printers) acts on a static rendering.

Export… and the `.docx` export are local.

## The sandboxed view

`SandboxedHTMLView` (`WatchtowerDesktop/Sources/Views/Common/SandboxedHTMLView.swift`) is used by the panel and by the code viewer's Preview.

- **Setup.** `WKWebsiteDataStore.nonPersistent()`, no `WKScriptMessageHandler` (no bridge), JavaScript and element full screen on. Camera and microphone requests are denied, the file picker returns nothing, and no new window opens.
- **WebRTC is off in the preferences**, so in every frame, a fresh `about:blank` iframe included. There is no public API: `lockDown` calls WebKit's `_setPeerConnectionEnabled:` through a typed IMP after `responds(to:)` and reads it back. It uses no KVC, which could throw an uncatchable exception. If WebKit lacks the selector, `lockDown` returns the reason, the view logs it (category `html-preview`) and still shows the page.
- A document-start script in every frame also removes `RTCPeerConnection`, `webkitRTCPeerConnection` and `RTCDataChannel`.
- DNS prefetch goes off the same way (`_setDNSPrefetchingEnabled:`), best effort. Content rules cover neither WebRTC nor DNS prefetch.
- **Fail closed.** Nothing loads until a content rule list (`HTMLPreviewPolicy.contentRules`) is installed, because the rules are the network barrier. A new list is added before the old one goes. A list that does not compile is logged, and the view shows **The preview could not be prepared: <reason>** instead of the page.
- The two lists compile once per launch into WebKit's default store as `watchtower.html-preview.{page,file}.v3`, one compile in flight per mode; the next view retries a failed one. Change the version when the rules change; the first compile removes the `.v2` lists.
- **Navigation.** Everything goes through `HTMLPreviewPolicy.allowsNavigation`: the page itself (any fragment), `about:` documents and, in file mode, a subframe under the folder with no hidden component. A clicked link, `location = …` and a form are cancelled.
- **Focus.** The panel does not take the keyboard on load, because the owner may be typing in the composer. The window and the code preview do, so arrow keys reach a deck at once.

**Content rules of a chat artifact:** block `.*`, then allow back only `about:`, `data:` and `blob:`. No network of any scheme. The rules of a workbench file are in the [file previews note](html-artifacts-file-previews.md).

## Links

WebKit connects to a link's host as soon as the link is activated, before the navigation policy and outside the content rules. So a page's own `a.click()` could carry text out in a host name even when the navigation is cancelled.

**On the Mac** the view turns WebKit's `LinkPreconnect` feature off in its preferences (`WebKitLinkPreconnect` in WatchtowerChatText, compiled for macOS only, private selectors). If the switch is missing, the view logs it and runs the page without JavaScript: no script can click a link, and the page still shows.

**On the iPhone** `SandboxedArtifactWebView` runs no page JavaScript at all.

- App Store review refuses private API (guideline 2.5.1), and no public setting stops the preconnect: a CSP, Lockdown Mode and a dead proxy in `proxyConfigurations` do not.
- A tap on a link in the markup preconnects with no script. So a user script in the app's own content world (`deadLinks`), which runs with page JavaScript off, cancels every click on a link (HTML, SVG with its animated address, MathML) before WebKit activates it.
- It also renames `shadowrootmode`, so declarative shadow roots stay inert: a closed one would hide its link from the click listener.
- The content rules stop a `rel=preconnect` hint in the markup.

Both views turn `allowsLinkPreview` off.

**The owner's click** (`HTMLPreviewPolicy.recordOwnerClicks`):

1. A script runs at document start in every frame, in an isolated content world (`SandboxedHTMLView.linkWorld`) that the page's scripts cannot see, and uses only its own prototypes.
2. A trusted click (`isTrusted`, which no script can forge) with `detail` 1 and the main button records its link's absolute URL and the time. Any other click clears the record.
3. When a cancelled `linkActivated` navigation (or a `target="_blank"` link, in `createWebViewWith`) has an `http`/`https` URL with a host (`HTMLPreviewPolicy.browserLink`), the coordinator takes the record from the navigation's source frame: once, and at most 1 s old (`takeOwnerClick`).
4. It hands the URL to `NSWorkspace` only when the two are equal.

So a script's click, Enter on a focused link (`detail` 0), a double-click's second click and a link whose `href` the page changes in its own click handler open nothing.

Accepted limits:

- A page may put a link of its choosing under the pointer, even over the whole page, so the owner's click may open a URL with text the page chose.
- Within 1 s of the owner's click on a link whose navigation the page prevented, a script's click on a detached link with the same URL opens it (only the URL the owner clicked).
- A page can keep any owner click from opening by starting a navigation of its own first.
- A link in a closed shadow root, or in a script-made `about:blank` frame, opens nothing.

## Threat model

HTML in a chat artifact can come from synced data (a Slack message, a mail, a Jira issue) through a prompt injection. So on the Mac the page runs JavaScript but loads nothing from any network scheme, has no bridge to Swift, no persistent storage, no new windows, no camera or microphone, and cannot navigate away. On the iPhone it runs no JavaScript. Its content goes to no browser and no networked app (CHAT-05); only the URL of a link the owner clicks does.

## Limits

- Chat html artifacts have no browser view. To share one, export the `.html` file and open it yourself.
- Html artifacts take no passage comments.

## Tests

- `Tests/SandboxedHTMLViewTests.swift`: off-screen views aimed at a loopback listener that counts connections, each with a control that does connect. It covers fetch, images and WebSocket, navigation and forms, WebRTC in every frame (`testWebRTCIsOffInThePreferencesForEveryFrame` shows a WebKit change in development), a missing selector, and a rule list that fails.
- Links: `testChat05_NoScriptLinkClickReachesTheNetwork` and `testChat05_TheOwnersClickOpensAWebLinkOnce` (real mouse events) there; `HTMLPreviewPolicyTests.testChat05_LinkPreconnectSwitch` and `testChat05_OnlyAWebLinkOpensInTheBrowser`.
- iPhone: `PhoneArtifactWebRTCTests.testNoPageScriptLinkClickReachesTheNetwork` and `testNoLinkInTheMarkupReachesTheNetwork`.
- CHAT-05: `ArtifactChat05ScanTests` scans the artifact-side files, `SandboxedHTMLView.swift` and `HTMLPreviewPolicy.swift`, and forbids `LocalPreviewServer`, `HTMLBrowserOpener`, `NWConnection` and `NWListener` there. `ArtifactActionsTests.testHTMLArtifactHasOnlyCopyExportAndView`.
- Grammar: `ArtifactParserTests.testHTMLKindIsKnownAndDoesNotTrackInnerFences`, `ArtifactContractFixtureTests`, and the Go `internal/chat` contract and prompt golden.
