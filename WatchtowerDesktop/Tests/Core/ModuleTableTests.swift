import Foundation
import XCTest
@testable import WatchtowerCore

/// The module table and what each module still needs (quiet start spec §2.2, §2.3).
final class ModuleTableTests: XCTestCase {
    private func inputs(
        _ connected: ConnectedSources = .none,
        off: Set<String> = [],
        boards: Bool = true,
        live: Bool = false,
        ai: BackgroundAIConsent.State = .allowedByOwner
    ) -> ReadinessInputs {
        ReadinessInputs(
            now: Date(timeIntervalSince1970: 0), disabledFeatureIDs: off, connected: connected, daemonRunning: true,
            daemonNotRunningSince: nil, syncProgress: nil, lastSyncTime: nil, latestRuns: [:], contentPresent: [],
            stamps: ReadinessStamps(), briefingHour: 8, pollIntervalMinutes: 15, runningBackfillStarts: [],
            memoryHasRun: false, backfillOff: false, jiraBoardsSelected: boards, slackLiveOnly: live, backgroundAI: ai)
    }

    private func gap(_ id: ModuleID, _ inputs: ReadinessInputs, policy: ManagedPolicy = .none) -> ModuleGap? {
        ModuleNeeds.evaluate(ModuleTable.row(id), inputs, policy: policy)
    }

    private func policy(sources: [String]? = nil, ai: Bool? = nil) -> ManagedPolicy { // swiftlint:disable:this discouraged_optional_boolean
        var policy = ManagedPolicy()
        policy.managed = true
        policy.allowedSources = sources
        policy.allowBackgroundAI = ai
        return policy
    }

    private let unanswered = BackgroundAIConsent.resolve(answer: nil, policy: nil)

    func testEveryModuleHasARow() {
        XCTAssertEqual(ModuleTable.rows.map(\.id), ModuleID.allCases, "one row each, in the table's order")
        for row in ModuleTable.rows {
            XCTAssertFalse(row.name.isEmpty)
            XCTAssertFalse(row.sentence.isEmpty, row.name)
            XCTAssertFalse(row.sentence.contains("{"), "\(row.name): an unfilled placeholder")
            XCTAssertFalse(row.parts.isEmpty, row.name)
        }
        let any = ModuleNeed.sources([.slack, .mail, .calendar, .jira, .linear])
        let expected: [ModuleID: [ModulePart]] = [
            .workbench: [ModulePart(need: .folder)],
            .watchman: [ModulePart(need: .workbench)],
            .meetings: [ModulePart(need: .sources([.calendar]))],
            .catchUp: [ModulePart(need: any)],
            .digests: [ModulePart("slack-digests", need: .sources([.slack])),
                       ModulePart("stream-digests", need: .sources([.mail, .jira, .linear]))],
            .people: [ModulePart("people-cards", need: .sources([.slack]), readsSlackDigests: true)],
            .memory: [ModulePart("memory", need: any)],
            .statistics: [ModulePart(need: .sources([.slack]))],
            .tracks: [ModulePart("tracks", need: .sources([.slack]), readsSlackDigests: true)],
            .morningBrief: [ModulePart("briefing", need: any), ModulePart("day-plan", need: any)],
            .ideaFinder: [ModulePart("ideas", need: .nothing)],
            .trackMyThreads: [ModulePart("tracks", need: .sources([.slack]), readsSlackDigests: true)]
        ]
        for row in ModuleTable.rows { XCTAssertEqual(row.parts, expected[row.id], row.name) }
        XCTAssertEqual(
            Set(ModuleTable.rows.filter(\.needsAI).map(\.id)),
            [.digests, .people, .memory, .tracks, .trackMyThreads, .morningBrief, .ideaFinder])
    }

    func testTryOpensTheFirstMissingStep() {
        let digestsOff: Set<String> = ["people-cards", "slack-digests"]
        XCTAssertEqual(gap(.people, inputs(off: digestsOff, ai: unanswered)), .step(.turnOn(["people-cards"])))
        XCTAssertEqual(gap(.people, inputs(off: ["slack-digests"], ai: unanswered)), .step(.connect([.slack])))
        XCTAssertEqual(
            gap(.people, inputs(.init(slack: true), off: ["slack-digests"], ai: unanswered)),
            .step(.turnOn(["slack-digests"])))
        XCTAssertEqual(gap(.people, inputs(.init(slack: true), ai: unanswered)), .step(.allowBackgroundAI))
        XCTAssertNil(gap(.people, inputs(.init(slack: true))))

        XCTAssertEqual(
            gap(.morningBrief, inputs(off: ["briefing", "day-plan"])), .step(.turnOn(["briefing", "day-plan"])))
        XCTAssertEqual(
            gap(.digests, inputs(off: ["slack-digests", "stream-digests"])), .step(.turnOn(["slack-digests"])))
        XCTAssertEqual(gap(.digests, inputs()), .step(.connect([.slack])))
        XCTAssertEqual(gap(.workbench, inputs(.all)), .step(.explain))
        XCTAssertEqual(gap(.watchman, inputs(.all)), .step(.explain))
    }

    func testWaitingForConsentOrDigestsIsNotSetUp() {
        XCTAssertEqual(gap(.memory, inputs(.init(calendar: true), ai: unanswered)), .step(.allowBackgroundAI))
        XCTAssertEqual(
            gap(.tracks, inputs(.init(slack: true), off: ["slack-digests"])), .step(.turnOn(["slack-digests"])))
        XCTAssertNil(gap(.catchUp, inputs(.init(slack: true), ai: unanswered)), "Catch Up asks for no consent")
    }

    /// One of two switches that is on and has its need is enough.
    func testOneSwitchOfTwoIsEnough() {
        XCTAssertNil(gap(.morningBrief, inputs(.init(mail: true), off: ["briefing"])))
        XCTAssertNil(gap(.digests, inputs(.init(mail: true), off: ["slack-digests"])))
        XCTAssertEqual(
            gap(.digests, inputs(.init(slack: true), off: ["slack-digests"])), .step(.turnOn(["slack-digests"])))
    }

    func testDigestsWithOneSource() {
        for connected in [ConnectedSources(mail: true), .init(jira: true), .init(linear: true), .init(slack: true)] {
            XCTAssertNil(gap(.digests, inputs(connected)), "\(connected)")
        }
        XCTAssertEqual(gap(.digests, inputs(.init(calendar: true))), .step(.connect([.slack])))
    }

    func testJiraWithoutABoardIsNotSetUp() {
        let jira = ConnectedSources(jira: true)
        for id in [ModuleID.memory, .catchUp, .digests, .morningBrief] {
            XCTAssertEqual(gap(id, inputs(jira, boards: false)), .step(.chooseJiraBoards), id.rawValue)
            XCTAssertNil(gap(id, inputs(jira)), id.rawValue)
        }
        XCTAssertNil(gap(.memory, inputs(.init(mail: true, jira: true), boards: false)), "mail is enough")
    }

    func testIdeaFinderNeedsNoSource() {
        XCTAssertNil(gap(.ideaFinder, inputs()))
        XCTAssertEqual(gap(.ideaFinder, inputs(ai: unanswered)), .step(.allowBackgroundAI))
    }

    func testSlackLiveOnlyIsNotASource() {
        let live = ConnectedSources(slackLive: true)
        for id in [ModuleID.statistics, .people, .memory, .digests, .catchUp] {
            XCTAssertEqual(gap(id, inputs(live, live: true)), .step(.connectFullSlack), id.rawValue)
        }
        XCTAssertEqual(gap(.meetings, inputs(live, live: true)), .step(.connect([.calendar])))
        XCTAssertNil(gap(.memory, inputs(.init(mail: true, slackLive: true), live: true)))
    }

    func testClosedByOrganization() {
        let noSlack = policy(sources: ["google"])
        for id in [ModuleID.people, .tracks, .trackMyThreads, .statistics] {
            XCTAssertEqual(gap(id, inputs(), policy: noSlack), .closed, id.rawValue)
        }
        let all: Set<ModuleSource> = [.mail, .calendar]
        XCTAssertEqual(gap(.memory, inputs(), policy: noSlack), .step(.connect(all)))
        XCTAssertEqual(gap(.digests, inputs(), policy: noSlack), .step(.connect([.mail])))
        XCTAssertEqual(
            gap(.digests, inputs(off: ["slack-digests", "stream-digests"]), policy: noSlack),
            .step(.turnOn(["stream-digests"])))
        XCTAssertEqual(gap(.memory, inputs(.init(slack: true)), policy: noSlack), .step(.connect(all)),
                       "a forbidden source that is still connected does not count")
        XCTAssertEqual(gap(.meetings, inputs(), policy: policy(sources: ["slack"])), .closed)

        let noAI = policy(ai: false)
        for row in ModuleTable.rows {
            XCTAssertEqual(gap(row.id, inputs(.all), policy: noAI) == .closed, row.needsAI, row.name)
        }
        XCTAssertNotEqual(gap(.ideaFinder, inputs(), policy: policy(sources: [])), .closed, "it needs no source")
        XCTAssertNotEqual(gap(.workbench, inputs(), policy: policy(sources: [], ai: false)), .closed)
    }
}
