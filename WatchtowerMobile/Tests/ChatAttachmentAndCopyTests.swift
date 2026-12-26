import ChatUI
import ChatWire
import ImageIO
import UIKit
import UniformTypeIdentifiers
import WatchtowerChatText
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The phone's attachment rules (spec §4.5): HEIC → JPEG, images over 5 MB downsized, and the 30 MB a message
/// carries. The Mac's limits through the shared `attachment_limit_cases.json` are ChatWire's
/// `ChatAttachmentLimitsTests`.
final class ChatAttachmentPickerTests: XCTestCase {
    /// A square image of random pixels (nothing for a codec to squeeze), encoded as `type`.
    private func image(side: Int, type: UTType) throws -> Data {
        var pixels = [UInt8](repeating: 0, count: side * side * 4)
        var seed: UInt64 = 0x9E37_79B9_7F4A_7C15
        for index in pixels.indices {
            seed = seed &* 6_364_136_223_846_793_005 &+ 1_442_695_040_888_963_407
            pixels[index] = index % 4 == 3 ? 255 : UInt8(truncatingIfNeeded: seed >> 33)
        }
        let provider = try XCTUnwrap(CGDataProvider(data: Data(pixels) as CFData))
        let cgImage = try XCTUnwrap(CGImage(
            width: side, height: side, bitsPerComponent: 8, bitsPerPixel: 32, bytesPerRow: side * 4,
            space: CGColorSpaceCreateDeviceRGB(), bitmapInfo: CGBitmapInfo(rawValue: CGImageAlphaInfo.noneSkipLast.rawValue),
            provider: provider, decode: nil, shouldInterpolate: false, intent: .defaultIntent
        ))
        let out = NSMutableData()
        let destination = try XCTUnwrap(CGImageDestinationCreateWithData(out, type.identifier as CFString, 1, nil))
        CGImageDestinationAddImage(destination, cgImage, [kCGImageDestinationLossyCompressionQuality: 1.0] as CFDictionary)
        XCTAssertTrue(CGImageDestinationFinalize(destination))
        return out as Data
    }

    func testAHEICPhotoBecomesAJPEG() throws {
        let heic = try image(side: 64, type: .heic)
        XCTAssertTrue(ChatAttachmentPrep.isHEIF(heic))
        let prepared = try ChatAttachmentPrep.prepare(data: heic, fileName: "IMG_0001.HEIC").get()
        XCTAssertEqual(prepared.mime, "image/jpeg")
        XCTAssertEqual(prepared.name, "IMG_0001.jpg")
        XCTAssertEqual(prepared.data.prefix(3), Data([0xFF, 0xD8, 0xFF]))
    }

    func testAnImageOverFiveMegabytesIsDownsizedToFit() throws {
        let big = try image(side: 1_400, type: .png)
        XCTAssertGreaterThan(Int64(big.count), ChatAttachmentLimits.imageLimit, "the sample must start over the limit")
        let prepared = try ChatAttachmentPrep.prepare(data: big, fileName: "board.png").get()
        XCTAssertLessThanOrEqual(Int64(prepared.data.count), ChatAttachmentLimits.imageLimit)
        XCTAssertEqual(prepared.mime, "image/jpeg")
        XCTAssertEqual(prepared.name, "board.jpg")
    }

    func testAMessageCarriesAtMostThirtyMegabytesEncoded() {
        let pdf = (mime: "application/pdf", size: Int64(20 << 20))
        XCTAssertTrue(ChatAttachmentLimits.fitsMessage([pdf]))
        XCTAssertFalse(ChatAttachmentLimits.fitsMessage([pdf, (mime: "image/png", size: Int64(4 << 20))]), "base64 counts 4/3")
        XCTAssertTrue(ChatAttachmentLimits.fitsMessage([(mime: "text/plain", size: Int64(29 << 20))]), "text goes as it is")
    }

    func testARetriedFileGetsAFreshUploadID() {
        let file = ComposerAttachment(
            id: "u1", name: "a.md", mime: "text/markdown", size: 3, file: URL(fileURLWithPath: "/dev/null"), state: .failed("x")
        )
        let retried = file.retried()
        XCTAssertNotEqual(retried.id, "u1")
        XCTAssertEqual(retried.state, .ready)
    }
}

/// The draft's files as the shared composer's chips (#1822 T13): the upload state and Retry come through
/// `ChatComposerShellFiles`.
@MainActor
final class ChatDraftFileChipTests: XCTestCase {
    func testDraftFilesRenderAsSharedChipsWithUploadState() throws {
        let center = ChatsCenter(sender: ChatSender { _, _, _ in "" }) { _ in }
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: 7))
        XCTAssertNil(center.attach(data: Data("log".utf8), fileName: "build.log", conversation: 7))
        center.drafts.update(7) { draft in
            draft.attachments[0].state = .uploading
            draft.attachments[1].state = .failed("refused")
        }
        let failedID = center.drafts.draft(7).attachments[1].id
        let files = try XCTUnwrap(ChatConversationView.draftFiles(center.drafts.draft(7).attachments, center: center,
                                                                  conversation: 7))
        XCTAssertEqual(files.attachments.map(\.name), ["notes.md", "build.log"])
        XCTAssertEqual(files.progress.uploading, [0], "an upload in flight shows progress")
        XCTAssertEqual(files.progress.failed, [1])
        let chips = AttachmentChipsView(attachments: files.attachments, onRemove: files.onRemove, onRetry: files.onRetry,
                                        progress: files.progress).chips
        XCTAssertEqual(chips.map(\.state), [.importing, .failed])
        XCTAssertTrue(chips[0].removeDisabled, "an uploading file cannot be removed")
        XCTAssertNil(chips[0].onRetry)
        chips[1].onRetry?()
        let retried = center.drafts.draft(7).attachments[1]
        XCTAssertNotEqual(retried.id, failedID, "Retry is the center's: a fresh upload id")
        XCTAssertEqual(retried.state, .ready)
        XCTAssertNil(ChatConversationView.draftFiles([], center: center, conversation: 7))
    }
}

/// The offline copy (spec §6.4, D10): kept across a relaunch, within its budget evicted by last opened, deleted
/// with the hub link; the prefetch takes the 20 most recent chats, one at a time, once per chat per hour, in the
/// foreground and while the hub answers.
@MainActor
final class ChatOfflineCopyTests: XCTestCase {
    private var directory: URL!

    override func setUp() async throws {
        directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
    }

    override func tearDown() async throws {
        try? FileManager.default.removeItem(at: directory)
    }

    private func payload(_ id: Int64, text: String = "Hi") throws -> Data {
        let json: [String: Any] = [
            "conversation": ["id": id, "title": "Chat \(id)"],
            "messages": [["id": 1, "role": "assistant", "text": text, "created_at": 1_800_000_000]]
        ]
        return try JSONSerialization.data(withJSONObject: json)
    }

    func testTheCopySurvivesARelaunch() throws {
        let path = directory.appendingPathComponent(ChatOfflineCopy.fileName).path
        let classes = ProtectionClasses()
        do {
            let copy = try FileProtection.$observer.withValue({ url, type in classes.note(url, type) }, operation: {
                try ChatOfflineCopy(path: path)
            })
            try copy.saveFeed(conversationID: 3, payload: try payload(3, text: "Colleague B leads it"))
            try copy.savePage(conversationID: 3, beforeMessageID: 1, payload: Data(#"{"messages":[],"has_more":false}"#.utf8))
            try copy.markPrefetched(conversationID: 3, at: ChatFixture.now)
        }
        let reopened = try ChatOfflineCopy(path: path)
        let held = try XCTUnwrap(try reopened.held(conversationID: 3))
        XCTAssertEqual(held.feed?.messages.first?.text, "Colleague B leads it")
        XCTAssertEqual(held.pages.keys.sorted(), [1])
        XCTAssertEqual(try reopened.prefetchedAt()[3], ChatFixture.now)
        XCTAssertNil(try reopened.held(conversationID: 4), "never loaded here")
        XCTAssertEqual(classes.set[URL(fileURLWithPath: path).path], .completeUntilFirstUserAuthentication)
        if let kept = try FileProtection.protection(of: URL(fileURLWithPath: path)) {
            XCTAssertEqual(kept, .completeUntilFirstUserAuthentication, "on a device the class is kept")
        }
    }

    /// m8: a copy that does not open leaves the tab working in memory, with its line; no path (the demo) has none.
    func testACopyThatDoesNotOpenShowsItsLineAndTheTabStillWorks() throws {
        // A folder where the file should be: SQLite cannot open it.
        let blocked = directory.appendingPathComponent(ChatOfflineCopy.fileName, isDirectory: true)
        try FileManager.default.createDirectory(at: blocked, withIntermediateDirectories: true)
        let opened = HubSession.openChatCopy(path: blocked.path)
        XCTAssertNil(opened.copy)
        XCTAssertTrue(opened.unavailable)
        let center = ChatsCenter(sender: RecordingChatSender().sender, copy: opened.copy, copyUnavailable: opened.unavailable)
        XCTAssertEqual(
            center.copyNotice,
            "Saved chats are off on this phone — chats can't be read offline and an unsent message won't survive a restart."
        )
        try center.copy.saveFeed(conversationID: 3, payload: try payload(3))
        XCTAssertNotNil(try center.copy.held(conversationID: 3), "the in-memory copy still holds what the tab shows")

        XCTAssertFalse(HubSession.openChatCopy(path: nil).unavailable)
        XCTAssertNil(ChatsCenter(sender: RecordingChatSender().sender).copyNotice)
        let fine = HubSession.openChatCopy(path: directory.appendingPathComponent("other.sqlite").path)
        XCTAssertNotNil(fine.copy)
        XCTAssertFalse(fine.unavailable)
    }

    func testOverBudgetTheLongestUnopenedChatGoesFirst() throws {
        let one = try payload(1)
        let copy = try ChatOfflineCopy(path: nil, budget: Int64(one.count * 2))
        for id: Int64 in [1, 2] { try copy.saveFeed(conversationID: id, payload: try payload(id)) }
        try copy.markOpened(conversationID: 1)
        try copy.markOpened(conversationID: 2)
        try copy.saveFeed(conversationID: 3, payload: try payload(3)) // prefetched, never opened
        try copy.saveFeed(conversationID: 4, payload: try payload(4))
        try copy.markOpened(conversationID: 4)
        try copy.evict()
        XCTAssertLessThanOrEqual(try copy.totalBytes(), Int64(one.count * 2))
        XCTAssertNil(try copy.held(conversationID: 3), "never opened goes first")
        XCTAssertNil(try copy.held(conversationID: 1), "then the oldest opened")
        XCTAssertNotNil(try copy.held(conversationID: 4))
    }

    func testTheCopyGoesWithTheHubLink() throws {
        let paths = HubPaths(groupDirectory: directory.appendingPathComponent("group"), localDirectory: directory.appendingPathComponent("local"),
                             recordingsBase: directory.appendingPathComponent("rec"))
        try paths.prepare("hub-1")
        let copy = try ChatOfflineCopy(path: paths.chatCopyPath("hub-1"))
        try copy.saveFeed(conversationID: 1, payload: try payload(1))
        XCTAssertTrue(FileManager.default.fileExists(atPath: paths.chatCopyPath("hub-1")))
        for folder in HubPaths.chatTempDirectories("hub-1") {
            try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
            try Data("x".utf8).write(to: folder.appendingPathComponent("staged"))
        }
        try paths.removeHubFiles("hub-1")
        XCTAssertFalse(FileManager.default.fileExists(atPath: paths.chatCopyPath("hub-1")))
        for folder in HubPaths.chatTempDirectories("hub-1") {
            XCTAssertFalse(FileManager.default.fileExists(atPath: folder.path), "staged and sealed chat files go with the link")
        }
    }

    func testThePrefetchCadence() async throws {
        let recorder = RecordingChatSender()
        var clock = ChatFixture.now
        let copy = try ChatOfflineCopy(path: nil)
        let prefetch = ChatPrefetcher(sender: recorder.sender, copy: copy) { clock }
        let list = ChatList(conversations: (1...25).map { ChatFixture.conversation(Int64($0), ago: Double($0) * 60) })

        prefetch.step(list: list, online: false)
        prefetch.setForeground(false)
        prefetch.step(list: list, online: true)
        await Task.yield()
        XCTAssertTrue(recorder.sent.isEmpty, "offline or in the background: nothing")

        prefetch.setForeground(true)
        prefetch.step(list: list, online: true)
        prefetch.step(list: list, online: true)
        try await poll({ recorder.sent.count == 1 }, "one request")
        await Task.yield()
        let first = ChatFeedRequestParams(conversationID: 1, purpose: .prefetch)
        XCTAssertEqual(try recorder.params(ChatFeedRequestParams.self), [first], "one at a time")

        var sent: [Int64] = [1]
        for _ in 0..<30 {
            prefetch.feedsArrived([sent.last ?? 0])
            prefetch.step(list: list, online: true)
            await Task.yield()
            await Task.yield()
            sent = try recorder.params(ChatFeedRequestParams.self).map(\.conversationID)
        }
        XCTAssertEqual(sent, Array(1...20), "the 20 most recent, newest first, each once")

        clock = clock.addingTimeInterval(ChatPrefetcher.interval)
        prefetch.feedsArrived([20])
        prefetch.step(list: list, online: true)
        try await poll({ recorder.sent.count == 21 }, "an hour later")
        XCTAssertEqual(try recorder.params(ChatFeedRequestParams.self).last?.conversationID, 1)
    }
}

/// A `chat_answer` push opens its chat (spec §4.7).
@MainActor
final class NotificationRouterChatTests: XCTestCase {
    func testAChatAnswerOpensItsConversation() {
        let info: [AnyHashable: Any] = [
            WorkAlertContent.Key.hub: "hub-1", WorkAlertContent.Key.event: WorkAlertPayload.Event.chatAnswer.rawValue,
            WorkAlertContent.Key.key: "chat:t:complete", WorkAlertContent.Key.conversation: "42"
        ]
        let destination = AlertDestination.destination(userInfo: info)
        XCTAssertEqual(destination, .chat(hubID: "hub-1", conversationID: 42))
        XCTAssertEqual(destination?.hubID, "hub-1")

        let navigation = AppNavigation()
        navigation.show(.chat(hubID: "hub-1", conversationID: 42))
        XCTAssertEqual(navigation.tab, .chats)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute(id: 42)])
    }

    func testAChatAnswerWithoutAConversationOpensNothing() {
        let info: [AnyHashable: Any] = [WorkAlertContent.Key.hub: "hub-1", WorkAlertContent.Key.event: "chat_answer"]
        XCTAssertNil(AlertDestination.destination(userInfo: info))
    }

    func testTheOpenChatGetsNoBanner() {
        let chat = AlertDestination.chat(hubID: "hub-1", conversationID: 42)
        XCTAssertEqual(AlertDestination.foregroundOptions(for: chat, onScreen: chat), [])
        XCTAssertEqual(AlertDestination.foregroundOptions(for: chat, onScreen: .chat(hubID: "hub-1", conversationID: 7)), [.banner, .sound])
    }
}

/// CHAT-05 on the phone: the artifact files only open or copy.
final class PhoneArtifactChat05ScanTests: XCTestCase {
    func testTheArtifactFilesSendNothing() throws {
        let app = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerMobile
        let files = [
            // The phone's artifact sheet is ChatUI's viewer and its iOS parts (unified chat T9; the phone's own copies
            // are gone).
            app.deletingLastPathComponent().appendingPathComponent("WatchtowerChat/Sources/ChatUI/Artifacts/ArtifactViewer.swift"),
            app.deletingLastPathComponent().appendingPathComponent("WatchtowerChat/Sources/ChatUI/Platform/iOS/ArtifactViewerParts.swift"),
            app.deletingLastPathComponent()
                .appendingPathComponent("WatchtowerChat/Sources/ChatUI/Platform/iOS/SandboxedArtifactWebView.swift"),
            // The artifact links the reply resolves (shared with the Mac).
            app.deletingLastPathComponent()
                .appendingPathComponent("WatchtowerChatText/Sources/WatchtowerChatText/ArtifactLinks.swift")
        ]
        for file in files {
            let name = file.lastPathComponent
            let source = try String(contentsOf: file, encoding: .utf8)
            for banned in ["URLSession", "enqueue", "send(", "ActionOutbox", "ChatSender", "addScriptMessageHandler"] {
                XCTAssertFalse(source.contains(banned), "\(name) must not use \(banned)")
            }
        }
    }

    /// #3347: App Store review refuses private API (2.5.1) and scans the binary for selector names, so a source the
    /// phone compiles looks no selector up by name; a file that does is macOS only as a whole.
    func testNoPhoneSourceLooksUpASelectorByName() throws {
        let repo = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let roots = ["WatchtowerMobile", "WatchtowerChat/Sources", "WatchtowerChatText/Sources", "WatchtowerKit/Sources",
                     "WatchtowerInterface/Sources"]
        for root in roots {
            let folder = repo.appendingPathComponent(root)
            let files = FileManager.default.enumerator(at: folder, includingPropertiesForKeys: nil)
            var scanned = 0
            while let file = files?.nextObject() as? URL {
                if ["DerivedData", "Tests", ".build"].contains(file.lastPathComponent) { files?.skipDescendants(); continue }
                guard file.pathExtension == "swift" else { continue }
                scanned += 1
                let source = try String(contentsOf: file, encoding: .utf8)
                guard ["NSSelectorFromString", "Selector((", "Selector(\""].contains(where: source.contains) else { continue }
                let macOnly = source.hasPrefix("#if os(macOS)") && !source.contains("\n#else")
                XCTAssertTrue(macOnly, "\(file.lastPathComponent) looks up a selector by name on the phone")
            }
            XCTAssertGreaterThan(scanned, 0, "\(root) has sources")
        }
    }

    func testTheHTMLPolicyBlocksEveryRemoteLoad() throws {
        // The phone's page gets the Mac's chat-artifact rules (one policy, `HTMLPreviewPolicy`, unified chat F20).
        let contentRules = HTMLPreviewPolicy.contentRules(allowFiles: false)
        let rules = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentRules.utf8)) as? [[String: Any]])
        let first = try XCTUnwrap(rules.first)
        XCTAssertEqual((first["action"] as? [String: String])?["type"], "block")
        XCTAssertEqual((first["trigger"] as? [String: String])?["url-filter"], ".*")
        let allowed = rules.dropFirst().compactMap { ($0["trigger"] as? [String: String])?["url-filter"] }
        XCTAssertEqual(allowed, ["^about:", "^data:", "^blob:"])
        XCTAssertTrue(HTMLPreviewPolicy.allowsNavigation(to: URL(string: "about:blank"), isMainFrame: true, page: nil))
        XCTAssertFalse(HTMLPreviewPolicy.allowsNavigation(to: URL(string: "https://example.com"), isMainFrame: true, page: nil))
        XCTAssertFalse(HTMLPreviewPolicy.allowsNavigation(to: URL(string: "file:///etc/hosts"), isMainFrame: true, page: nil))
        XCTAssertFalse(HTMLPreviewPolicy.allowsNavigation(to: nil, isMainFrame: true, page: nil))
    }
}

/// The artifact sheet's buttons (spec §6.2, mockup 3b).
final class ChatArtifactActionsTests: XCTestCase {
    private func artifact(_ kind: String, meta: [String: String] = [:], content: String = "Body") -> ChatArtifactContent {
        ChatArtifactContent(key: "k", kind: kind, title: "Design review", version: 2, meta: meta, content: content, contentCut: false)
    }

    private func table(_ artifact: ChatArtifactContent, timeZone: TimeZone = .current) -> ChatArtifactActions {
        ChatArtifactActions(artifact.draft, timeZone: timeZone)
    }

    private func query(_ url: URL) -> [String: String] {
        Dictionary((URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems ?? []).map { ($0.name, $0.value ?? "") }) { $1 }
    }

    func testEmailOpensAMailtoWithEverythingEncoded() throws {
        let meta = ["to": "vendor@example.com", "subject": "Re: renewal & terms"]
        let actions = table(artifact("email", meta: meta, content: "Hello, a+b"))
        XCTAssertEqual(actions.buttons.map(\.title), ["Open in Mail", "Copy", "Share"])
        guard case let .open(url) = actions.buttons[0].effect else { return XCTFail("open") }
        XCTAssertTrue(url.absoluteString.hasPrefix("mailto:vendor%40example.com?"))
        XCTAssertEqual(query(url)["subject"], "Re: renewal & terms")
        XCTAssertEqual(query(url)["body"], "Hello, a+b")
        XCTAssertEqual(actions.buttons[1].effect, .copy("To: vendor@example.com\nSubject: Re: renewal & terms\n\nHello, a+b"))
    }

    func testEventOpensTheGoogleCalendarTemplate() throws {
        let utc = try XCTUnwrap(TimeZone(identifier: "UTC"))
        let event = artifact("event", meta: ["start": "2026-09-30T10:00:00+03:00", "location": "Room 4"], content: "Agenda")
        let actions = table(event, timeZone: utc)
        guard case let .open(url) = actions.buttons[0].effect else { return XCTFail("open") }
        XCTAssertTrue(url.absoluteString.hasPrefix("https://calendar.google.com/calendar/render?action=TEMPLATE&"))
        XCTAssertEqual(query(url)["text"], "Design review")
        XCTAssertEqual(query(url)["dates"], "20260930T070000Z/20260930T080000Z")
        XCTAssertEqual(query(url)["details"], "Agenda")
    }

    func testSlackCopiesTheTextAndOpensTheSlackApp() {
        let actions = table(artifact("slack", meta: ["channel": "#release"], content: "Release 1.4 is out"))
        XCTAssertEqual(actions.buttons[0].effect, .copyThenOpen(text: "Release 1.4 is out", url: URL(string: "slack://open")))
        let permalink = table(artifact("slack", meta: ["permalink": "https://acme.slack.com/archives/C1/p1"], content: "x"))
        XCTAssertEqual(permalink.buttons[0].effect, .copyThenOpen(text: "x", url: URL(string: "https://acme.slack.com/archives/C1/p1")))
    }

    func testCopyAndShareOnEveryKind() {
        for kind in ["document", "table", "code", "html", "email", "event", "slack"] {
            let titles = table(artifact(kind)).buttons.map(\.title)
            XCTAssertEqual(Array(titles.suffix(2)), ["Copy", "Share"], kind)
        }
        XCTAssertEqual(table(artifact("document")).buttons.count, 2, "a document only copies and shares")
        XCTAssertEqual(ChatArtifactActions.markdown(artifact("code", meta: ["language": "go"], content: "x := 1").draft), "```go\nx := 1\n```")
    }
}

/// The protection classes a test's code set (the simulator keeps none).
private final class ProtectionClasses: @unchecked Sendable {
    private let lock = NSLock()
    private var classes: [String: FileProtectionType] = [:]

    var set: [String: FileProtectionType] { lock.withLock { classes } }

    func note(_ url: URL, _ type: FileProtectionType) {
        lock.withLock { classes[url.path] = type }
    }
}

/// The hub fails a chat upload whose payload names no linked device (`device_not_linked`), so the ledger stamps the
/// phone's id on what it seals.
final class ChatUploadLedgerTests: XCTestCase {
    func testTheSealedUploadNamesTheLinkedPhone() async throws {
        let inner = InMemoryCloudTransport()
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("photo.png")
        try Data("png".utf8).write(to: file)

        let ledger = ChatUploadLedger(transport: try TestPhone.transport(over: inner), directory: dir, deviceID: "phone-1")
        try await ledger.upload(
            ChatAttachmentUploadPayload(uploadID: "U1", conversationID: 7, name: "photo.png", mime: "image/png", size: 3),
            file: file)

        let batch = try await TestPhone.hub(over: inner).changes(in: .relay, since: nil)
        let opened = try XCTUnwrap(batch.changed.first { $0.recordName == "chatupload-U1" })
        let sent = try RelayCoder.makeDecoder().decode(ChatAttachmentUploadPayload.self, from: opened.payload)
        XCTAssertEqual(sent.deviceID, "phone-1")
        XCTAssertEqual(sent.conversationID, 7)
        XCTAssertEqual(sent.status, .pending)
    }
}
