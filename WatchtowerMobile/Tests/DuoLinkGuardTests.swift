import Foundation
import XCTest

/// Every link on a screen that can sit in a tab's list column is a `RouteLink` (iPhone Duo spec §3): a
/// `NavigationLink(value:)` there would push onto the list column's own stack, which has no destinations, and do
/// nothing without an error. Source-reading: each Swift file under the six folders of the Inbox, Chats and Workbench
/// tabs is classified as a list-column file or a detail-only file, so a new file is classified before it can merge.
final class DuoLinkGuardTests: XCTestCase {
    /// The folders whose files are classified, under `WatchtowerMobile/Sources`.
    static let folders = [
        "Features/Inbox", "Features/Now", "Features/Usage", "Features/Chats", "Features/Asks", "Features/Workbench"
    ]

    /// Files drawn in a list column: the tabs' roots and what they draw inline. No `NavigationLink(value:)`.
    static let listColumnFiles = [
        "Features/Chats/ChatListView.swift",
        "Features/Chats/ChatsGateView.swift",
        "Features/Inbox/InboxBriefHistory.swift",
        "Features/Inbox/InboxQuietStartLines.swift",
        "Features/Inbox/InboxRootLayout.swift",
        "Features/Inbox/InboxTabView.swift",
        "Features/Now/NowSections.swift",
        "Features/Usage/UsageInboxLine.swift",
        "Features/Workbench/BoardView.swift",
        "Features/Workbench/ReplicaFreshness.swift",
        "Features/Workbench/Watchman/WatchmanFoldStore.swift",
        "Features/Workbench/Watchman/WatchmanListBlock.swift",
        "Features/Workbench/Watchman/WatchmanMergeCardView.swift",
        "Features/Workbench/Watchman/WatchmanShield.swift",
        "Features/Workbench/WorkbenchAutomationsView.swift",
        "Features/Workbench/WorkbenchComponents.swift",
        "Features/Workbench/WorkbenchListView.swift",
        "Features/Workbench/WorkbenchView.swift"
    ]

    /// Files never drawn in a list column: detail screens, sheets, models.
    static let detailOnlyFiles = [
        "Features/Asks/AskAnswerer.swift",
        "Features/Asks/AskDraft.swift",
        "Features/Asks/AskFormModel+Parts.swift",
        "Features/Asks/AskFormModel+Status.swift",
        "Features/Asks/AskFormModel.swift",
        "Features/Asks/AskKindStyle.swift",
        "Features/Asks/AskText.swift",
        "Features/Asks/AskView.swift",
        "Features/Asks/AskViewModel.swift",
        "Features/Asks/CheckAskView.swift",
        "Features/Asks/QuestionAskView.swift",
        "Features/Asks/ReviewAskView.swift",
        "Features/Asks/ReviewParagraph.swift",
        "Features/Chats/ChatApprovalCardModel.swift",
        "Features/Chats/ChatAttachmentPicker.swift",
        "Features/Chats/ChatConversationView.swift",
        "Features/Chats/ChatOfflineCopy.swift",
        "Features/Chats/ChatScreenSight.swift",
        "Features/Chats/ChatSendCoordinator.swift",
        "Features/Chats/ChatTakenMessages.swift",
        "Features/Chats/ChatWireKitConformances.swift",
        "Features/Chats/ChatsCenter.swift",
        "Features/Chats/ChatsGateModel.swift",
        "Features/Chats/ImageAddMenu.swift",
        "Features/Chats/PhoneChatStyle.swift",
        "Features/Chats/RelayChatClient.swift",
        "Features/Inbox/HubTransport.swift",
        "Features/Inbox/InboxApprovalCard.swift",
        "Features/Inbox/InboxApprovalState.swift",
        "Features/Inbox/InboxCardDetailView.swift",
        "Features/Inbox/InboxCenter.swift",
        "Features/Inbox/InboxFolderView.swift",
        "Features/Inbox/InboxPhoneList.swift",
        "Features/Inbox/InboxPhoneText.swift",
        "Features/Inbox/InboxRefRow.swift",
        "Features/Inbox/InboxReplySheet.swift",
        "Features/Inbox/InboxShortBrief.swift",
        "Features/Inbox/InboxSwipeActions.swift",
        "Features/Inbox/InboxTuneSession+Waiting.swift",
        "Features/Inbox/InboxTuneSession.swift",
        "Features/Inbox/InboxTuneSheet.swift",
        "Features/Inbox/TuneChatClient.swift",
        "Features/Inbox/TuneWire.swift",
        "Features/Now/NotDeliveredModel.swift",
        "Features/Now/NotDeliveredView.swift",
        "Features/Now/NowAnswer.swift",
        "Features/Now/NowModel.swift",
        "Features/Now/NowStackRoute.swift",
        "Features/Now/RelayBannerModel.swift",
        "Features/Usage/MacLoadSection.swift",
        "Features/Usage/MacLoadWatch.swift",
        "Features/Usage/UsageReplicaModel.swift",
        "Features/Usage/UsageScreen.swift",
        "Features/Workbench/BoardFolds.swift",
        "Features/Workbench/BoardModel.swift",
        "Features/Workbench/BoardTargetDetailModel+Thread.swift",
        "Features/Workbench/BoardTargetDetailModel.swift",
        "Features/Workbench/BoardTargetDetailView.swift",
        "Features/Workbench/BoardWriteModel.swift",
        "Features/Workbench/BoardWriter.swift",
        "Features/Workbench/ConflictPrompt.swift",
        "Features/Workbench/NewBoardTargetSheet.swift",
        "Features/Workbench/PendingOverlay.swift",
        "Features/Workbench/PermissionCardModel.swift",
        "Features/Workbench/PostedComment.swift",
        "Features/Workbench/SendGuard.swift",
        "Features/Workbench/SessionActionsModel.swift",
        "Features/Workbench/SessionChatView.swift",
        "Features/Workbench/SessionChatViewModel.swift",
        "Features/Workbench/SessionCloseFlow.swift",
        "Features/Workbench/SessionDetailModel.swift",
        "Features/Workbench/SessionDetailViewModel.swift",
        "Features/Workbench/SessionInputSender.swift",
        "Features/Workbench/SessionReportView.swift",
        "Features/Workbench/SessionStartModels.swift",
        "Features/Workbench/SessionStarter.swift",
        "Features/Workbench/SheetFields.swift",
        "Features/Workbench/StagedImages.swift",
        "Features/Workbench/StartSessionFormModel.swift",
        "Features/Workbench/StartSessionSheet.swift",
        "Features/Workbench/Watchman/ProjectSetupPage.swift",
        "Features/Workbench/Watchman/SessionScreen.swift",
        "Features/Workbench/Watchman/WatchmanChatClient.swift",
        "Features/Workbench/Watchman/WatchmanChatParts.swift",
        "Features/Workbench/Watchman/WatchmanChatScreen.swift",
        "Features/Workbench/Watchman/WatchmanChatView.swift",
        "Features/Workbench/Watchman/WatchmanDecisionViews.swift",
        "Features/Workbench/Watchman/WatchmanDetailView.swift",
        "Features/Workbench/Watchman/WatchmanGoalSheet.swift",
        "Features/Workbench/Watchman/WatchmanLines.swift",
        "Features/Workbench/Watchman/WatchmanPhoneText.swift",
        "Features/Workbench/Watchman/WatchmanProgressRows.swift",
        "Features/Workbench/Watchman/WatchmanSessionCenter.swift",
        "Features/Workbench/Watchman/WatchmanSessionOverview.swift",
        "Features/Workbench/Watchman/WatchmanSessionPanel.swift",
        "Features/Workbench/Watchman/WatchmanStartFields.swift",
        "Features/Workbench/Watchman/WatchmanStartModel.swift",
        "Features/Workbench/Watchman/WatchmanStartProgressView.swift",
        "Features/Workbench/WatchmanReviewRows.swift",
        "Features/Workbench/WatchmanSettingsCenter.swift",
        "Features/Workbench/WatchmanSettingsControls.swift",
        "Features/Workbench/WatchmanSettingsView.swift",
        "Features/Workbench/WorkbenchAutomationsModel.swift",
        "Features/Workbench/WorkbenchImageStrip.swift",
        "Features/Workbench/WorkbenchModels.swift",
        "Features/Workbench/WorkbenchReplicaModel.swift",
        "Features/Workbench/WorkchatAgents.swift",
        "Features/Workbench/WorkchatAgentsSheet.swift",
        "Features/Workbench/WorkchatDraft.swift",
        "Features/Workbench/WorkchatLineProgress.swift",
        "Features/Workbench/WorkchatLiveLine.swift",
        "Features/Workbench/WorkchatModel.swift",
        "Features/Workbench/WorkchatStateCard.swift",
        "Features/Workbench/WorkchatView.swift"
    ]

    private var sources: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerMobile
            .appendingPathComponent("Sources")
    }

    func testListColumnFilesHaveNoValueLinks() throws {
        for file in Self.listColumnFiles {
            let source = try String(contentsOf: sources.appendingPathComponent(file), encoding: .utf8)
            XCTAssertFalse(source.contains("NavigationLink(value:"), "\(file) sits in a list column: use RouteLink")
        }
    }

    /// A list-column screen pushes nothing of its own (iPhone Duo spec §4): a `navigationDestination(item:)`
    /// there would push into the list column instead of the detail. Its pushes go on the tab's path.
    func testListColumnFilesHaveNoLocalPushes() throws {
        for file in Self.listColumnFiles {
            let source = try String(contentsOf: sources.appendingPathComponent(file), encoding: .utf8)
            for push in ["navigationDestination(item:", "navigationDestination(isPresented:"] {
                XCTAssertFalse(source.contains(push), "\(file) sits in a list column: push on the tab's path, not \(push)")
            }
        }
    }

    /// A session's Report pushed with `navigationDestination(isPresented:)` was laid out thousands of times inside one
    /// commit and held the main thread for up to minutes (#4134); with `(item:)` it is laid out a few times.
    /// Only for the tabs in two columns (`TabColumns`: Inbox, Chats, Workbench). The flag pushes of the subscription page
    /// (`MacsView`, `MacDetailView` in Settings, `WelcomeView` in onboarding) sit in one plain stack at every width.
    func testNoScreenOfTheColumnTabsIsPushedByAFlag() throws {
        let flagPush = #"navigationDestination\(\s*isPresented:"#
        XCTAssertNotNil("navigationDestination(\n    isPresented: $shows)".range(of: flagPush, options: .regularExpression))
        for file in Self.listColumnFiles + Self.detailOnlyFiles {
            let source = try String(contentsOf: sources.appendingPathComponent(file), encoding: .utf8)
            XCTAssertNil(source.range(of: flagPush, options: .regularExpression), "\(file): push with navigationDestination(item:)")
        }
    }

    func testEveryFileIsClassified() throws {
        let classified = Set(Self.listColumnFiles + Self.detailOnlyFiles)
        XCTAssertEqual(classified.count, Self.listColumnFiles.count + Self.detailOnlyFiles.count, "a file is in both lists")
        var found: [String] = []
        for folder in Self.folders {
            let root = sources.appendingPathComponent(folder)
            let walker = try XCTUnwrap(FileManager.default.enumerator(at: root, includingPropertiesForKeys: nil))
            for case let url as URL in walker where url.pathExtension == "swift" {
                found.append(folder + "/" + url.path.dropFirst(root.path.count + 1))
            }
        }
        XCTAssertFalse(found.isEmpty, "the sources were read")
        for file in found {
            XCTAssertTrue(classified.contains(file), "\(file) is neither a list-column nor a detail-only file")
        }
        for file in classified {
            XCTAssertTrue(found.contains(file), "\(file) is classified but gone")
        }
    }
}
