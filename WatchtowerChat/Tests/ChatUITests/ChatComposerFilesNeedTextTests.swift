import ChatWire
import XCTest
@testable import ChatUI

/// The Watchman chat's Send needs text: a message of files alone stays unsupported there (#3001 review), while the main
/// chat still sends one.
@MainActor
final class ChatComposerFilesNeedTextTests: XCTestCase {
    private var client: FakeChatClient!
    private var conversation: ChatConversationModel!
    private var composer: ChatComposerModel!

    override func setUp() async throws {
        client = FakeChatClient()
        conversation = ChatConversationModel(client: client, conversationID: 7, clock: ManualClock())
        composer = ChatComposerModel(conversation: conversation)
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [ChatUIFixtures.message(2, text: "Hi.")])))
    }

    override func tearDown() async throws {
        conversation.stop()
    }

    func testTheMainChatSendsFilesAlone() {
        XCTAssertFalse(composer.filesNeedText, "off by default")
        composer.hasShellAttachments = true
        XCTAssertTrue(composer.canSend, "a saved chat sends its files with no text")
    }

    func testFilesNeedTextHoldsSendUntilThereIsText() {
        composer.filesNeedText = true
        composer.hasShellAttachments = true
        XCTAssertFalse(composer.canSend, "files without text")
        composer.draft = "  "
        XCTAssertFalse(composer.canSend, "blank text is no text")
        composer.draft = "Look at this"
        XCTAssertTrue(composer.canSend, "files with text")
    }

    /// The composer view hands the model's flag to its field, so the field's own Send verdict agrees.
    func testTheFieldConfigCarriesTheFlag() {
        let plain = ChatComposerView.fieldConfig(ChatComposerFieldConfig(placeholder: "Ask"), model: composer)
        XCTAssertFalse(plain.filesNeedText)
        composer.filesNeedText = true
        let watchman = ChatComposerView.fieldConfig(ChatComposerFieldConfig(placeholder: "Ask"), model: composer)
        XCTAssertTrue(watchman.filesNeedText)
    }

    /// A blank edit of a message that keeps its files is sendable in the field too (#3014 codex re-review): the
    /// model's verdict alone would leave Send and Return off. Without the flag, or outside an edit, blank stays off.
    func testABlankEditThatKeepsFilesEnablesTheFieldsSend() {
        let field = ChatComposerFieldConfig(placeholder: "Ask")
        composer.beginEditing(ChatUIFixtures.message(2, role: "user", text: "Hi."))
        composer.draft = ""
        var config = ChatComposerView.fieldConfig(field, model: composer)
        XCTAssertFalse(ChatComposerField.canSend(text: composer.draft, hasAttachments: false, config: config))
        composer.editKeepsFiles = true
        config = ChatComposerView.fieldConfig(field, model: composer)
        XCTAssertTrue(config.hasPendingContent)
        XCTAssertTrue(ChatComposerField.canSend(text: composer.draft, hasAttachments: false, config: config))
        composer.cancelEditing()
        config = ChatComposerView.fieldConfig(field, model: composer)
        XCTAssertFalse(config.hasPendingContent, "the flag goes with the edit")
        XCTAssertFalse(ChatComposerField.canSend(text: "", hasAttachments: false, config: config))
    }
}
