import XCTest
@testable import WatchtowerChatText

/// The chat error table the Mac and the iPhone share (spec §5).
final class ChatErrorTextTests: XCTestCase {
    func testRetryableCodes() {
        for code in ["auth", "quota_exhausted", "attachment_unsupported", "workdir_unsafe", "tools_unverified"] {
            XCTAssertFalse(ChatErrorText.isRetryable(code), code)
        }
        for code in ["rate_limit", "provider_unavailable", "session_lost", "workbench_folder_unavailable", nil, "unknown"] {
            XCTAssertTrue(ChatErrorText.isRetryable(code), code ?? "nil")
        }
    }

    func testMessagesAndSignInHints() {
        XCTAssertEqual(ChatErrorText.message(for: "auth"), "The AI provider isn't signed in. Open Terminal and run: claude auth login")
        XCTAssertTrue(ChatErrorText.message(for: "auth", provider: "codex").hasSuffix("codex login"))
        XCTAssertEqual(ChatErrorText.message(for: "quota_exhausted"), "Limit reached after work started")
        XCTAssertEqual(ChatErrorText.message(for: nil), "Something went wrong while answering.")
        // A pre-approved change is not in Needs approval: the item comes first.
        XCTAssertEqual(ChatErrorText.message(for: "tools_unverified"),
                       "The assistant may already have made changes, and Watchtower couldn't check them. "
                       + "Check the item it was working on, and Inbox › Needs approval for anything still waiting, "
                       + "before asking again.")
        // The owner's repository is reached again, never deleted (#2595 final review).
        XCTAssertEqual(ChatErrorText.message(for: "workbench_folder_unavailable"),
                       "The workbench folder isn't available. Restore access to it, or reopen the chat, then try again.")
    }

    /// Go's `TestParts_SignInHintFollowsTheRegistry` pins the same commands. The empty provider differs: Go's "" names
    /// the default agent's command, as nil does here, while "" here shows the Settings text.
    func testSignInHintNamesEachProvidersCommand() {
        let settings = "Check its settings in Settings → AI."
        let table: [(String?, String)] = [
            (nil, "Open Terminal and run: claude auth login"),
            ("claude", "Open Terminal and run: claude auth login"),
            ("codex", "Open Terminal and run: codex login"),
            ("opencode", "Open Terminal and run: opencode auth login"),
            ("copilot", "Open Terminal and run: copilot login"),
            ("ollama", settings),
            ("nope", settings),
            // A row with no provider yet (automatic startup) names no command.
            ("", settings)
        ]
        for (provider, hint) in table {
            XCTAssertEqual(ChatErrorText.message(for: "auth", provider: provider), "The AI provider isn't signed in. " + hint,
                           provider ?? "nil")
        }
    }

    func testDetailIsTrimmedAndBounded() {
        XCTAssertNil(ChatErrorText.detail(" \n"))
        XCTAssertEqual(ChatErrorText.detail(" x \n"), "x")
        XCTAssertEqual(ChatErrorText.detail(String(repeating: "y", count: 700))?.count, ChatErrorText.detailLimit + 1)
    }
}
