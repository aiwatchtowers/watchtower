import XCTest
@testable import WatchtowerDesktop
import WatchtowerTestSupport

@MainActor
final class CalendarSetupChatViewModelTests: XCTestCase {

    private func makeSnapshot(
        caldavURL: String = "",
        hasPassword: Bool = false,
        hasFeedURL: Bool = false,
        lastConnectionError: String? = nil
    ) -> CalendarFormSnapshot {
        CalendarFormSnapshot(
            caldavURL: caldavURL, username: "user@example.com",
            hasPassword: hasPassword, hasFeedURL: hasFeedURL,
            lastConnectionError: lastConnectionError
        )
    }

    private func block(_ json: String) -> String {
        "```watchtower-caldav-settings\n\(json)\n```"
    }

    // MARK: - Parser

    func testParserFullBlock() {
        let raw = "Here you go.\n" + block(
            #"{"url": "https://caldav.icloud.com", "username": "u@icloud.com"}"#
        )
        let parsed = CalendarSettingsParser.parse(raw)

        XCTAssertEqual(parsed.patch, CalendarSettingsPatch(
            url: "https://caldav.icloud.com", username: "u@icloud.com"
        ))
        XCTAssertEqual(parsed.text, "Here you go.")
    }

    func testParserPartialBlock() {
        let parsed = CalendarSettingsParser.parse(block(#"{"url": "https://caldav.yandex.ru"}"#))

        XCTAssertEqual(parsed.patch, CalendarSettingsPatch(url: "https://caldav.yandex.ru"))
    }

    func testParserMalformedJSONIsNoOp() {
        let parsed = CalendarSettingsParser.parse("Try this.\n" + block("{not json at all"))

        XCTAssertNil(parsed.patch)
        XCTAssertEqual(parsed.text, "Try this.", "even a malformed block is machine junk — stripped from display")
    }

    func testParserNoBlockLeavesTextUntouched() {
        let parsed = CalendarSettingsParser.parse("Which calendar do you use?")

        XCTAssertNil(parsed.patch)
        XCTAssertEqual(parsed.text, "Which calendar do you use?")
    }

    /// A password / feed_url / ics_url key must be dropped — the patch type
    /// cannot even carry a credential.
    func testParserDropsCredentialKeys() {
        let parsed = CalendarSettingsParser.parse(block(
            #"{"url": "https://caldav.fastmail.com", "password": "hunter2", "feed_url": "https://x/secret.ics", "ics_url": "https://y/secret.ics"}"#
        ))

        XCTAssertEqual(parsed.patch, CalendarSettingsPatch(url: "https://caldav.fastmail.com"))
        XCTAssertFalse(parsed.text.contains("hunter2"))
        XCTAssertFalse(parsed.text.contains("secret.ics"))
    }

    func testParserStripsBlockFromDisplayedText() {
        let raw = "iCloud needs these settings:\n\n" + block(#"{"url": "https://caldav.icloud.com"}"#)
            + "\n\nNow create an app-specific password."
        let parsed = CalendarSettingsParser.parse(raw)

        XCTAssertFalse(parsed.text.contains("watchtower-caldav-settings"))
        XCTAssertFalse(parsed.text.contains("caldav.icloud.com"))
        XCTAssertTrue(parsed.text.contains("iCloud needs these settings:"))
        XCTAssertTrue(parsed.text.contains("Now create an app-specific password."))
    }

    func testParserLastOfSeveralBlocksWins() {
        let raw = block(#"{"url": "https://first.example.com"}"#) + "\nActually, better:\n"
            + block(#"{"url": "https://second.example.com"}"#)
        let parsed = CalendarSettingsParser.parse(raw)

        XCTAssertEqual(parsed.patch?.url, "https://second.example.com")
        XCTAssertFalse(parsed.text.contains("first.example.com"), "all blocks are stripped, not just the last")
    }

    // MARK: - Prompt privacy

    /// The privacy boundary is structural: `CalendarFormSnapshot` has no
    /// password slot and no feed-URL slot, so the prompt can only ever carry
    /// the filled/empty markers.
    func testFormStateBlockCarriesOnlyCredentialFilledMarkers() {
        let filled = CalendarSetupPrompt.formStateBlock(
            makeSnapshot(caldavURL: "https://caldav.icloud.com", hasPassword: true, hasFeedURL: true)
        )
        XCTAssertTrue(filled.contains("Password field: filled"))
        XCTAssertTrue(filled.contains("ICS feed URL field: filled"))

        let empty = CalendarSetupPrompt.formStateBlock(makeSnapshot())
        XCTAssertTrue(empty.contains("Password field: empty"))
        XCTAssertTrue(empty.contains("ICS feed URL field: empty"))
    }

    func testSendCarriesFormStateAndNeverTheCredentialValues() async throws {
        // The form's SecureField and ICS field hold these values — they never
        // enter the snapshot (no fields for them), so they cannot appear in
        // any prompt.
        let formPassword = "s3cr3t-hunter2"
        let secretFeedURL = "https://calendar.google.com/calendar/ical/private-abc123/basic.ics"
        let mock = MockClaudeService(events: [.text("ok"), .done])
        let vm = CalendarSetupChatViewModel(aiService: mock)

        vm.inputText = "у меня айклауд"
        vm.snapshotProvider = {
            self.makeSnapshot(caldavURL: "https://caldav.icloud.com", hasPassword: true, hasFeedURL: true)
        }
        vm.send()
        try await waitUntil { !vm.isStreaming }

        let prompt = try XCTUnwrap(mock.prompts.first)
        XCTAssertTrue(prompt.contains("=== CURRENT FORM STATE ==="))
        XCTAssertTrue(prompt.contains("CalDAV server URL: https://caldav.icloud.com"))
        XCTAssertTrue(prompt.contains("Password field: filled"))
        XCTAssertTrue(prompt.contains("ICS feed URL field: filled"))
        XCTAssertTrue(prompt.hasSuffix("у меня айклауд"), "user text follows the form state")
        XCTAssertFalse(prompt.contains(formPassword))
        XCTAssertFalse(prompt.contains(secretFeedURL))
    }

    func testSystemPromptNeverTeachesACredentialKey() {
        let prompt = CalendarSetupPrompt.systemPrompt
        XCTAssertTrue(prompt.contains("NEVER ask for, accept, or repeat"))
        XCTAssertFalse(prompt.contains(#""password":"#),
                       "the settings-block example must not teach a password key")
        XCTAssertFalse(prompt.contains(#""feed_url":"#),
                       "the settings-block example must not teach a feed-URL key")
    }

    // MARK: - Settings application

    func testTurnCompleteAppliesSettingsAndStripsBlock() async throws {
        let reply = "iCloud it is — I filled in the settings. Now create an app-specific password.\n"
            + block(#"{"url": "https://caldav.icloud.com", "username": "u@icloud.com"}"#)
        let mock = MockClaudeService(events: [.turnComplete(reply), .done])
        let vm = CalendarSetupChatViewModel(aiService: mock)
        var applied: CalendarSettingsPatch?
        vm.onApplySettings = { applied = $0 }

        vm.inputText = "icloud"
        vm.snapshotProvider = { self.makeSnapshot() }
        vm.send()
        try await waitUntil { !vm.isStreaming }

        XCTAssertEqual(applied, CalendarSettingsPatch(
            url: "https://caldav.icloud.com", username: "u@icloud.com"
        ))
        let displayed = try XCTUnwrap(vm.messages.last)
        XCTAssertFalse(displayed.text.contains("watchtower-caldav-settings"))
        XCTAssertTrue(displayed.text.contains("I filled in the settings"))
    }

    func testBlockOnlyReplyShowsPlaceholder() async throws {
        let mock = MockClaudeService(
            events: [.turnComplete(block(#"{"url": "https://caldav.fastmail.com"}"#)), .done]
        )
        let vm = CalendarSetupChatViewModel(aiService: mock)
        var applied: CalendarSettingsPatch?
        vm.onApplySettings = { applied = $0 }

        vm.inputText = "fastmail"
        vm.snapshotProvider = { self.makeSnapshot() }
        vm.send()
        try await waitUntil { !vm.isStreaming }

        XCTAssertEqual(applied?.url, "https://caldav.fastmail.com")
        XCTAssertEqual(vm.messages.last?.text, "(filled in the settings on the left)")
    }

    func testStreamErrorDoesNotApplyPartialSettings() async throws {
        struct Boom: Error {}
        let vm = CalendarSetupChatViewModel(aiService: MockClaudeService(error: Boom()))
        var applied: CalendarSettingsPatch?
        vm.onApplySettings = { applied = $0 }

        vm.inputText = "icloud"
        vm.snapshotProvider = { self.makeSnapshot() }
        vm.send()
        try await waitUntil { !vm.isStreaming }

        XCTAssertNil(applied)
        XCTAssertNotNil(vm.errorMessage)
    }

    // MARK: - Ephemeral chat behavior

    func testGreetingIsLocalAndNeverSentToAI() async {
        let mock = MockClaudeService()
        let vm = CalendarSetupChatViewModel(aiService: mock)

        vm.seedGreetingIfNeeded()
        vm.seedGreetingIfNeeded()
        await untilObserved { !vm.messages.isEmpty }

        XCTAssertEqual(vm.messages.count, 1, "greeting seeds once")
        XCTAssertEqual(vm.messages.first?.role, .assistant)
        XCTAssertTrue(mock.prompts.isEmpty, "the greeting is local — no AI call")
    }

    func testConnectionErrorTurnCarriesErrorAndSnapshot() async throws {
        let mock = MockClaudeService(events: [.text("Use an app-specific password."), .done])
        let vm = CalendarSetupChatViewModel(aiService: mock)

        vm.snapshotProvider = {
            self.makeSnapshot(caldavURL: "https://caldav.icloud.com", hasPassword: true,
                              lastConnectionError: "401 Unauthorized")
        }
        vm.sendConnectionError("401 Unauthorized", pressed: false)
        try await waitUntil { !vm.isStreaming }

        XCTAssertEqual(vm.messages.first?.role, .user)
        XCTAssertTrue(try XCTUnwrap(vm.messages.first?.text).contains("401 Unauthorized"))
        let prompt = try XCTUnwrap(mock.prompts.first)
        XCTAssertTrue(prompt.contains("Last connection error: 401 Unauthorized"))
        XCTAssertTrue(prompt.contains("=== CURRENT FORM STATE ==="))
    }

    // MARK: - Helpers

    /// Re-checks `cond` on every change of the observable state it reads
    /// (`untilObserved`): no clock, no deadline.
    private func waitUntil(_ cond: @escaping @MainActor () -> Bool) async throws {
        await untilObserved(cond)
    }

    // MARK: - Unreadable or empty replies

    func testParserReportsWhetherABlockWasThere() {
        XCTAssertTrue(CalendarSettingsParser.parse("Try this.\n" + block("{not json at all")).blockFound)
        XCTAssertFalse(CalendarSettingsParser.parse("Which calendar do you use?").blockFound)
    }

    func testAnUnreadableBlockAloneSaysTheFormWasNotFilled() async throws {
        let vm = CalendarSetupChatViewModel(aiService: MockClaudeService(events: [.text(block("{oops")), .done]))
        var applied: CalendarSettingsPatch?
        vm.onApplySettings = { applied = $0 }
        vm.snapshotProvider = { self.makeSnapshot() }
        vm.inputText = "icloud"
        vm.send()
        try await waitUntil { !vm.isStreaming }
        XCTAssertNil(applied)
        XCTAssertEqual(vm.messages.last?.text, "(Couldn't apply the suggested settings — fill them in on the left.)")
        XCTAssertEqual(vm.engine.messages.last?.message.status, "complete")
    }

    func testAnUnreadableBlockNextToProseAddsTheNotice() async throws {
        let reply = "I've filled in the server URL.\n" + block("{oops")
        let vm = CalendarSetupChatViewModel(aiService: MockClaudeService(events: [.text(reply), .done]))
        vm.snapshotProvider = { self.makeSnapshot() }
        vm.inputText = "icloud"
        vm.send()
        try await waitUntil { !vm.isStreaming }
        XCTAssertEqual(vm.messages.map(\.role), [.user, .assistant, .system])
        XCTAssertEqual(vm.messages[1].text, "I've filled in the server URL.")
        XCTAssertEqual(vm.messages[2].text, "Couldn't apply the suggested settings — fill them in on the left.")
    }

    func testAnEmptyReplyIsAFailureThatCanBeRetried() async throws {
        let vm = CalendarSetupChatViewModel(aiService: MockClaudeService(events: [.done]))
        vm.snapshotProvider = { self.makeSnapshot() }
        vm.inputText = "icloud"
        vm.send()
        try await waitUntil { !vm.isStreaming }
        XCTAssertEqual(vm.engine.messages.last?.message.status, "error")
        XCTAssertTrue(vm.engine.canRetry)
        XCTAssertNotNil(vm.errorMessage)
    }
}
