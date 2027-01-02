# Previews of workbench HTML files

An `.html` or `.htm` file in a workbench folder can be looked at in the code viewer (**Source | Preview**) or through **Open in Browser**, which serves it from a loopback server. The web view, its lock-down and its link rules are shared with chat artifacts: see [html-artifacts.md](html-artifacts.md).

An agent-written file is no more trusted than a chat artifact, but it is the owner's own file in the owner's own folder. So it gets its folder's files and five CDN hosts, and nothing else.

## In the code viewer

`Views/Workbench/CodeHTMLPreview.swift` (it also holds `HTMLBrowserOpener`) gives the active tab **Source | Preview**, Reload, Present and **Open in Browser**. Preview overlays the web view on the still-mounted Monaco editor.

- It loads again on every `CodeFileBuffer.diskText` change (an autosave, or another process writing the file) and on Reload. It shows the disk version, so an unsaved edit appears after its autosave.
- `CodeHTMLPreview.content` first applies `LocalPreviewHTTP.servableFolder` within the code root, as the browser does. A file in a hidden folder below the root shows **Files in a hidden folder are not previewed.**

### How files reach the page

The file loads as `wtpreview://<token>/<path>` through `SandboxedHTMLSchemeHandler`. `file:` never loads.

- **Token.** Each load gets a fresh random token (`serve`), so a late request from the page before is never answered from the next folder.
- **What is served** is what `HTMLPreviewReply.reply` allows: `HTMLPreviewPolicy.previewFile` through `LocalPreviewHTTP.resolve`, so inside the folder, no hidden file or folder, and no symlink out of the folder or into a hidden one (`notes.js` → `.secrets/config.js`, `x` → `.git`).
- **Size.** At most `maxFileBytes` (100 MB), else 413. A `Range` gets 206 with `Content-Range`; a start past the end gets 416.
- **Reading.** Off the main thread, in 256 KB chunks; the next read comes after the last is handed over. A task WebKit stops gets nothing more.
- **Headers.** `X-Content-Type-Options: nosniff`, `no-store`, and the server's content types (UTF-8 for text) plus audio and video by system type.

**CSP of the top-level page** (`HTMLPreviewPolicy.inAppContentSecurityPolicy`): the browser's source directives with `connect-src` and `worker-src` `'none'`, frames of its own files allowed, and no `sandbox`. `'unsafe-eval'` is on so that template compilers in a deck run; it opens no channel while the other two stay `'none'`. The browser CSP keeps eval off.

**CSP of every other reply** (a framed file, a subresource, a refusal) is `framedContentSecurityPolicy`: the same, prefixed with `sandbox allow-scripts`. A framed file runs in an opaque origin, so the page cannot read it (`contentDocument` is null). The coordinator names the top-level page with `setPage` after `serve`. The match is on the URL path, so the page framing itself is the only unsandboxed frame.

### Content rules

The chat artifact's rules (nothing but `about:`, `data:`, `blob:`), plus:

- `wtpreview:` for resource types document, image, style-sheet, script, font, media and svg-document, never fetch or XHR;
- `https:` from the CDN allowlist for script, style-sheet, font and image only, so a CDN deck such as reveal.js works. `HTMLPreviewPolicy.cdnHosts`, an owner decision: `cdn.jsdelivr.net`, `cdnjs.cloudflare.com`, `unpkg.com`, `fonts.googleapis.com`, `fonts.gstatic.com`.

Still blocked: fetch/XHR, WebSocket, media and raw loads, documents and frames over the network, every other host, and plain http/ws for any type.

**JSON modules.** A JSON module is a script-type request, so the rules cannot tell it apart and the handler refuses it. `.json`, `.map`, `.jsonld`, `.webmanifest` and `.geojson` go out as `text/plain` with `nosniff`, and a request whose `Accept` starts with `application/json` gets 406.

**Frames.** `allowsNavigation` lets a subframe show another file of the same load (scheme and token) with no hidden segment. The handler then refuses links into hidden files.

### The blocked-resources line

`CodeHTMLBlockedBanner` shows **Blocked N external resources: host1, host2, host3… · M hidden files** (at most three hosts) when the file asks to load something the preview blocks. Blocked resources are never fetched on the page's behalf (owner decision).

`HTMLBlockedResources.scan` reads the source on disk, not the running page, off the main thread, once per disk version.

- It skips comments and the raw text of `<script>`, `<pre>`, `<textarea>`, `<xmp>` and `<noscript>`.
- It takes `src`, `srcset`, `poster`, `background`, `<object data>`, CSS `url(…)` and `@import`, and the `href` of a `<link>` that loads (style sheet, icon, preload, modulepreload, prefetch; never canonical, alternate, preconnect, dns-prefetch or manifest). Links, forms and `<base>` are not resources.
- An external URL counts unless it is `https:` on a `cdnHosts` host and an allowed type. Frames, video, audio, `<source src>`, `<track>`, `<embed>` and `<object>` count even on an allowed host. A relative URL with a hidden component counts as a hidden file.
- Distinct URLs count once. A URL that a script builds is blocked but not counted.

## In the browser

`LocalPreviewServer` (WatchtowerCore, Network.framework) serves workbench folders only, never a chat artifact.

- **Lifetime.** One per app, started by the first **Open in Browser**, stopped on every termination (`TrayAppDelegate.applicationWillTerminate`), whether the quit closes or keeps the sessions.
- **Binding.** `NWListener` with `requiredLocalEndpoint` 127.0.0.1, port `.any`, `acceptLocalOnly`.
- **Registrations.** Each folder (`folder:<path>`) gets a 32-byte random hex token as the first path segment. Registering it again keeps the token. `unregister(id:)` removes one; `stop()` forgets all.
- **Which folders.** Only one that `LocalPreviewHTTP.servableFolder` accepts within the tab's code root (the workbench folder or its session worktree): inside the root, with no hidden component below it. The root itself may sit in a hidden folder (`<repo>/.claude/worktrees/<slug>`), but `~/.ssh` under a home-folder workbench is refused (`Failure.refused`): "Files in a hidden folder are not opened in the browser."
- **Threads.** Requests are read on a serial queue and answered on a concurrent one, so a big file holds up no other connection. A client that has not finished its header within 15 s is dropped; the send is not timed.
- **Streaming.** `respond` never reads a file: a 200 carries `file` and its stat'ed `Content-Length`. The server sends the file in 256 KB chunks and reads the next after the last is sent. A HEAD never opens the file. A file that shrank since the stat cuts the connection rather than send a short body as whole; one that cannot be opened answers 404.
- **URLs.** File names are percent-encoded with `%` itself encoded, so `report%20final.html` round-trips.

`LocalPreviewHTTP` (`LocalPreviewRouting.swift`) is the pure half:

- **Parsing.** Request line and `Host` header, 16 KB header cap, origin-form targets only, HTTP/1.0 and 1.1, a doubled Host refused.
- **Host check.** `127.0.0.1:<port>` or `localhost:<port>`, else 403 (DNS rebinding).
- **Methods.** GET and HEAD only, else 405 with `Allow`. An unknown token is 404.
- **`resolve`.** Percent-decoding per segment; no empty, `.`, `..` or dot-prefixed segment, and no separator or NUL inside one. The symlink-resolved file must lie under the symlink-resolved root, with no hidden component below it. Only regular files, so there is no directory listing.
- **Size.** A file over 100 MB gets 413 after a stat, never read.
- **Content types.** A fixed table. No video, because there is no Range support and Safari needs it; audio plays but may not seek.
- **Headers on every response.** `Cache-Control: no-store`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Connection: close` and the CSP below, where `<cdns>` is `https://<host>` for each `cdnHosts` entry (`LocalPreviewHTTP.contentSecurityPolicy`).

```
sandbox allow-scripts; default-src 'self'; script-src 'self' 'unsafe-inline' <cdns>;
style-src 'self' 'unsafe-inline' <cdns>; img-src 'self' data: blob: <cdns>;
font-src 'self' data: <cdns>; media-src 'self' blob:; connect-src 'none'; frame-src 'none';
child-src 'none'; worker-src 'none'; object-src 'none'; form-action 'none'; base-uri 'none'
```

## Threat model

- **In the app** the page's script cannot read a sibling file's text through fetch or XHR, a frame or a JSON module import. It can load a sibling as a script, style sheet, image, font or media, and what those expose to a script stays readable (a style sheet's rules, a `<track>` file's cues, an image's pixels).
- **CDN requests** can carry data in their path, but none of the five hosts hands its request logs to the page's author. Do not widen the list to any https host: a page could then carry data out in an image URL.
- **In the browser** `sandbox` without `allow-same-origin` gives an opaque origin: no cookies or storage shared with anything else on 127.0.0.1, no popups, no forms. The page cannot read sibling files as text, but can load them as in the app.
- **In the browser a page can still navigate to other sites** (`location = …`, a link). That is fine for the owner's own files; the token never leaks in a Referer.
- **The server is not a door.** Loopback only, a 256-bit token per folder, read-only, and it opens no connection (`testChat05LoopbackServerNeverConnectsOut` scans `LocalPreviewServer.swift` for `URLSession`, `NWConnection(`, `Process(` and `CLIRunner`).

## Limits

- The browser does not reload by itself; refresh by hand.
- Resources outside the file's folder (`../assets/…`) do not load, in the app or the browser.
- A link to another file of the folder opens nothing in the app.
- No video in the browser, and no file over 100 MB.
- Frames of the folder's other files work in the app but are blank in the browser (`frame-src 'none'`).
- Folder registrations are not removed before quit.

## Tests

- `Tests/Core/LocalPreviewRoutingTests.swift`: parsing, Host, tokens, traversal (encoded too), dot-files, symlinks, hidden roots, CSP on every response, the CDN allowlist, files handed over unread.
- `Tests/Core/LocalPreviewServerTests.swift`: a live server; registrations, odd file names, HEAD, empty and multi-chunk files, a big file beside another request.
- `Tests/Core/HTMLPreviewPolicyTests.swift`: the rule JSON per mode, that it compiles in WebKit, file resolution, byte ranges, navigation.
- `Tests/Core/HTMLPreviewReplyTests.swift` and `Tests/SandboxedHTMLSchemeHandlerTests.swift`: headers, CSP, only the top-level page unsandboxed, statuses, chunks, a stale token, a stopped task.
- `Tests/Core/HTMLBlockedResourcesTests.swift`: the blocked-resources line.
- `Tests/SandboxedHTMLViewTests.swift`: file mode in a real view, including hidden files, frames and hosts off the allowlist.
