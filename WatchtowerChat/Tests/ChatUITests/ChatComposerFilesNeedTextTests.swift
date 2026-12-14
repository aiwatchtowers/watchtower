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
}
