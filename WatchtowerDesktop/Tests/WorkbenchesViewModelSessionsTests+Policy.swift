import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

extension WorkbenchesViewModelSessionsTests {
    /// POLICY-03 fails closed for a session agent the policy does not know
    /// (a registry row added after the policy's list): a Claude-only policy
    /// refuses to start or resume it, never reading it as Claude.
    func testAClaudeOnlyPolicyRefusesAThirdSessionAgent() async throws {
        let saved = AgentRegistry.shared.snapshot
        AgentRegistry.shared.replace(.bundled(adding: "sample-agent", displayName: "Sample"))
        defer { AgentRegistry.shared.replace(saved) }
        let sample = try XCTUnwrap(AgentKind(rawValue: "sample-agent"))
        let p = try await workbenchWithFolder()
        let row = try await insertSession(.init(projectID: p, kind: .agent(sample), title: "s", folderPath: acme, agentSessionID: nil))
        let vm = makeVM()
        vm.managedPolicy = { ManagedPolicy.normalize(["AllowedAIProviders": ["claude"]]) }
        let refusal = "policy: AI provider sample-agent is not allowed by your organization (allowed: claude)"

        await vm.open(row)
        XCTAssertEqual(vm.sessionErrors[p], "Could not open the session: " + refusal)
        await vm.startFresh(row)
        XCTAssertEqual(vm.sessionErrors[p], "Could not start the session: " + refusal)
        await vm.newSession(projectID: p, agent: sample)
        XCTAssertEqual(vm.sessionErrors[p], refusal)
        XCTAssertTrue(launches.isEmpty)
        let count = try await pool.read { try Int.fetchOne($0, sql: "SELECT COUNT(*) FROM terminal_sessions") }
        XCTAssertEqual(count, 1, "no new row for the refused start")
    }

    /// A configured default agent no row has (`workbench.default_agent:
    /// sample-agent`, or `Codex`) refuses the start, naming the id and
    /// Settings → System → Workbench — never the generic "Only a workbench agent
    /// session…", never a policy refusal, never run as another agent.
    func testAnUnknownDefaultAgentRefusesTheStartNamingIt() async throws {
        let p = try await workbenchWithFolder()
        for id in ["sample-agent", "Codex"] {
            for policy in [ManagedPolicy.none, ManagedPolicy.normalize(["AllowedAIProviders": ["claude"]])] {
                let vm = makeVM()
                vm.readDefaultAgent = { AgentKind(registryID: id) }
                vm.managedPolicy = { policy }
                await vm.newSession(projectID: p)
                XCTAssertEqual(vm.sessionErrors[p], AgentChoicePresentation.unknownDefaultAgentRefusal(AgentKind(registryID: id)))
                XCTAssertTrue(vm.sessionErrors[p]?.contains("\"\(id)\"") == true)
            }
        }
        XCTAssertTrue(launches.isEmpty)
        let count = try await pool.read { try Int.fetchOne($0, sql: "SELECT COUNT(*) FROM terminal_sessions") }
        XCTAssertEqual(count, 0, "no row for a refused start")
    }

    /// A run that ended without the record of its start is not a failed resume:
    /// the row is started again as it is.
    func testALaunchThatIsNotRecordedIsNoFailedResume() async throws {
        let preparing = try XCTUnwrap(AgentKind.allCases.first { $0.row?.caps.preparesSession == true })
        let p = try await workbenchWithFolder()
        for (record, failed) in [(SessionRunRecord.missing, false), (.recorded, true), (.unknown, true)] {
            let row = try await insertSession(.init(
                projectID: p, kind: XCTUnwrap(TerminalSession.Kind(rawValue: preparing.rawValue)), title: "s", folderPath: acme,
                agentSessionID: XCTUnwrap(preparing.session.newSessionID())
            ))
            let vm = makeVM() // sets the center's own `agentLaunchArgs`
            center.agentLaunchArgs = { _, _, _ in AgentLaunchArgs(binary: "/Users/example/bin/agent", pathPrepend: "", args: []) }
            await vm.open(row)
            clock += 1
            XCTAssertEqual(launches.last?.rowID, row.id)
            processes.last?.runRecord = record
            processes.last?.exit(GoSessionStartContract.runNotMarkedExit)
            XCTAssertEqual(vm.resumeFailed.contains(row.id), failed, "\(record)")
        }
    }

    /// A background reopen the Desktop launches itself is confirmed by the
    /// run's mark too; one that never reached the host is a failure, a run
    /// still going unmarked after the last look is running.
    func testABackgroundReopenIsConfirmedByTheRunsMark() async throws {
        let preparing = try XCTUnwrap(AgentKind.allCases.first { $0.row?.caps.preparesSession == true })
        let p = try await workbenchWithFolder()
        let cases: [(SessionRunRecord, WorkbenchesViewModel.TargetStartError?)] = [
            (.missing, .failed(GoSessionStartContract.runNotMarkedReason)), (.unreached, .failed(GoSessionStartWait.noReason)),
            (.recorded, nil), (.pending, nil)
        ]
        for (record, want) in cases {
            let row = try await insertSession(.init(
                projectID: p, kind: XCTUnwrap(TerminalSession.Kind(rawValue: preparing.rawValue)), title: "s", folderPath: acme,
                agentSessionID: XCTUnwrap(preparing.session.newSessionID())
            ))
            let vm = makeVM() // sets the center's own `agentLaunchArgs`
            center.agentLaunchArgs = { _, _, _ in AgentLaunchArgs(binary: "/Users/example/bin/agent", pathPrepend: "", args: []) }
            newRunRecord = .pending
            var looks = 0
            vm.startConfirmationSleep = { [weak self] _ in
                looks += 1
                if looks == 2 { self?.processes.last?.runRecord = record }
            }
            var thrown: WorkbenchesViewModel.TargetStartError?
            do {
                _ = try await vm.resume(row, placement: .background)
            } catch let error as WorkbenchesViewModel.TargetStartError {
                thrown = error
            }
            XCTAssertEqual(thrown, want, "\(record)")
            XCTAssertEqual(looks, record == .pending ? WorkbenchesViewModel.startConfirmationPolls : 2, "\(record)")
        }
    }

    /// A session closed or deleted while its start is being confirmed is not
    /// a started one.
    func testASessionClosedDuringTheConfirmationIsNotStarted() async throws {
        let preparing = try XCTUnwrap(AgentKind.allCases.first { $0.row?.caps.preparesSession == true })
        let p = try await workbenchWithFolder()
        for deletes in [false, true] {
            let row = try await insertSession(.init(
                projectID: p, kind: XCTUnwrap(TerminalSession.Kind(rawValue: preparing.rawValue)), title: "s", folderPath: acme,
                agentSessionID: XCTUnwrap(preparing.session.newSessionID())
            ))
            let vm = makeVM()
            center.agentLaunchArgs = { _, _, _ in AgentLaunchArgs(binary: "/Users/example/bin/agent", pathPrepend: "", args: []) }
            newRunRecord = .pending
            var looks = 0
            vm.startConfirmationSleep = { [weak self] _ in
                looks += 1
                guard looks == 2 else { return }
                if deletes { await vm.delete(row) } else { await self?.center.close(sessionID: row.id) }
            }
            var thrown: WorkbenchesViewModel.TargetStartError?
            do {
                _ = try await vm.resume(row, placement: .background)
            } catch let error as WorkbenchesViewModel.TargetStartError {
                thrown = error
            }
            XCTAssertEqual(thrown, .closedElsewhere, "deletes: \(deletes)")
            XCTAssertEqual(looks, 2)
        }
    }
}
