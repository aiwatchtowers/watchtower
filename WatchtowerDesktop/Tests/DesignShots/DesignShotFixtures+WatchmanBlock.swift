import DesignKit
import SwiftUI
@testable import WatchtowerDesktop
import WatchtowerCore

/// Every panel under "A blocked task, opened" of the mockup `watchman-panel-progress` (#1397), in its order, four to a
/// sheet at the panel's ideal width; then the narrowest and widest ones, and the journal's row. Sample data only.
@MainActor
enum WatchmanBlockShotFixtures {
    private typealias Presses = @MainActor (WatchmanBlockDesk, WatchmanBlockDesk.Card) async -> Void

    @MainActor
    private struct Sample {
        let name: String
        var block: WatchmanBlock?
        var target: Int64 = 1006
        /// Brings the desk to the state: presses against a fake CLI that answers `result`.
        var result = WatchmanSettleResult.done(told: false)
        var presses: Presses = { _, _ in }
        var details = false
    }

    private static let since = Date(timeIntervalSince1970: 1_796_862_900) // 00:35 UTC
    private static let trial = "Delete trial-export? It is outside the project and holds old files."

    static var shots: [DesignShot] {
        let all = samples
        let sheets = stride(from: 0, to: all.count, by: 4).map { Array(all[$0..<min($0 + 4, all.count)]) }
        return sheets.enumerated().map { index, sheet in
            DesignShot(name: "watchman-block-\(index + 1)", prepare: { try await view(sheet, widths: [300]) },
                       size: NSSize(width: 1330, height: 520))
        } + [
            DesignShot(name: "watchman-block-narrow",
                       prepare: { try await view([all[1], all[13], all[16]], widths: [240]) }, size: NSSize(width: 840, height: 560)),
            DesignShot(name: "watchman-block-long",
                       prepare: { try await view([long, longStep], widths: [240]) }, size: NSSize(width: 560, height: 820)),
            DesignShot(name: "watchman-block-failed", prepare: { try await view(failedShots, widths: [300]) },
                       size: NSSize(width: 1330, height: 420)),
            DesignShot(name: "watchman-block-board", prepare: { try await board([
                ("A step for you", other(4, "Sign in to the test account.", buttons: [.done, .cant])),
                ("Waits for another task", other(5, "Waits for #6, Export settings.", note: "Goes on by itself.", waits: true)),
                ("Cannot be read", nil)
            ]) }, size: NSSize(width: 1200, height: 560)),
            DesignShot(name: "watchman-block-board-narrow", prepare: { try await board([
                ("A stopped command", stop(trial)), ("A long one", longBlock(shows: true))
            ], width: 360) }, size: NSSize(width: 800, height: 640)),
            DesignShot(name: "watchman-block-board-reading", prepare: boardReading, size: NSSize(width: 760, height: 160)),
            DesignShot(name: "watchman-block-goal", prepare: heldGoal, size: NSSize(width: 640, height: 520)),
            DesignShot(name: "watchman-block-journal-pressed", prepare: { try await journal(pressed: true) },
                       size: NSSize(width: 760, height: 900)),
            DesignShot(name: "watchman-block-wide",
                       prepare: { try await view([all[1], all[13]], widths: [440]) }, size: NSSize(width: 980, height: 520)),
            DesignShot(name: "watchman-block-journal", prepare: { try await journal(pressed: false) }, size: NSSize(width: 760, height: 900))
        ]
    }

    private static func stop(
        _ lines: String...,
        note: String = "",
        buttons: [WatchmanBlock.Button] = [.allow, .deny],
        prefill: String = "",
        command: String = "rm -r /Volumes/share/trial-export",
        shows: Bool = false
    ) -> WatchmanBlock {
        WatchmanBlock(row: 1, lines: lines, note: note, buttons: buttons, prefill: prefill, itemID: 31, command: command,
                      showCommand: shows, reason: "Stopped at 00:35: a delete outside the project", since: since,
                      agentWords: "The old export takes the space the trial needs.")
    }

    private static func other(
        _ row: Int,
        _ line: String,
        note: String = "",
        buttons: [WatchmanBlock.Button] = [],
        waits: Bool = false
    ) -> WatchmanBlock {
        WatchmanBlock(row: row, needsOwner: !waits, lines: [line], note: note, buttons: buttons, itemID: row == 3 ? 32 : 0,
                      askID: row == 2 ? 41 : 0, since: since)
    }

    private static func ask(_ button: WatchmanBlock.Button) -> Presses {
        { desk, card in await desk.press(button, on: card) { nil } }
    }

    private static func denyWithNote(_ desk: WatchmanBlockDesk, _ card: WatchmanBlockDesk.Card) async {
        await desk.press(.deny, on: card) { nil }
        desk.setNote("Use the test share", on: card)
    }

    private static func allowTwice(_ desk: WatchmanBlockDesk, _ card: WatchmanBlockDesk.Card) async {
        await desk.press(.allow, on: card) { nil }
        await desk.confirm(card) { nil }
    }

    private static var samples: [Sample] {
        let main = "Send this work to the main branch?"
        let merge = "Merge pull request #48?"
        let ended = "The agent's session has ended. A new one will ask again."
        return [
            Sample(name: "A stopped command", block: stop(trial)),
            Sample(name: "Details open", block: stop(trial), details: true),
            Sample(name: "A push to main", block: stop(main)),
            Sample(name: "Several actions", block: stop(main, "Publish a release?")),
            Sample(name: "Allow, second press", block: stop(trial), presses: ask(.allow)),
            Sample(name: "Don't allow", block: stop(trial), presses: denyWithNote),
            Sample(name: "A question", block: other(2, "Which folder should the trial run use?", buttons: [.answer])),
            Sample(name: "A Watchman item", block: other(3, "Start the trial run tonight?", buttons: [.decide])),
            Sample(name: "A step for you", block: other(4, "Connect the test share on this Mac.", buttons: [.done, .cant])),
            Sample(name: "Waits for another task", block: other(5, "Waits for #6, One-week trial run.",
                                                                note: "Goes on by itself.", waits: true), target: 1031),
            Sample(name: "Nobody said", block: other(6, "Watchman asked the agent what it needs.", waits: true), target: 1031),
            Sample(name: "The agent did not answer",
                   block: other(6, "The agent cannot say what it needs. What should it do?", buttons: [.send]), target: 1031),
            Sample(name: "The yes ran out", block: stop(trial, note: "The agent did not use it in time.")),
            Sample(name: "A button failed", block: stop(trial), result: .failed("the database is busy"), presses: allowTwice),
            Sample(name: "After a press", presses: ask(.done)),
            Sample(name: "Settled meanwhile", result: .settled, presses: ask(.done)),
            Sample(name: "The session has ended", block: stop(trial, note: ended, buttons: [.startAgain, .deny])),
            Sample(name: "A deletion", block: stop("Delete the main branch on the server?")),
            Sample(name: "A merge", block: stop("Merge pull request #48, “Export settings”?")),
            Sample(name: "It moved", block: stop("Pull request #48 has new commits. Merge it as it is now?")),
            Sample(name: "Another repository", block: stop("Merge pull request #48, “Export settings”, in acme/other?")),
            Sample(name: "Being read", block: stop(merge, note: "Reading the pull request…", buttons: [.deny])),
            Sample(name: "Cannot be read", block: stop(merge, note: "Could not read pull request #48: GitHub does not answer",
                                                       buttons: [.retry, .deny])),
            Sample(name: "None named", block: stop("The agent did not say which pull request.", buttons: [.deny],
                                                   prefill: "Name the pull request.")),
            Sample(name: "No plain question", block: stop("Run this command?", command: "git send-pack origin trial", shows: true)),
            Sample(name: "Waits outside", block: other(5, "Waits: the vendor sends the test key.",
                                                       note: "Checked again on 27 Dec, 09:00.", waits: true), target: 1031),
            Sample(name: "The outside wait ran out", block: other(5, "Is this still waiting? The vendor sends the test key.",
                                                                  buttons: [.goOn, .keep]), target: 1031),
            Sample(name: "Not handed, no step", block: other(6, "The agent did not say what it needs.", buttons: [.ask, .unblock]),
                   target: 1031),
            Sample(name: "Not handed, wait over", block: other(5, "#6 is finished. Go on?", buttons: [.goOn]), target: 1031),
            Sample(name: "Answered", block: other(4, "You answered. The agent goes on.", waits: true), target: 1031),
            Sample(name: "Nobody reads it", block: stop(
                merge, note: "Pull request #48 is not read yet. Watchtower's background service may be off.", buttons: [.retry, .deny])),
            Sample(name: "Wait over, no session", block: other(5, "#6 is finished. Go on?", buttons: [.startAgain]), target: 1031),
            Sample(name: "On hold", block: other(0, "You put this task on hold.", buttons: [.goOn], waits: true), target: 1031)
        ]
    }

    private static var utc: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }

    private static func view(_ samples: [Sample], widths: [CGFloat]) async throws -> AnyView {
        var panels: [(String, AnyView)] = []
        for sample in samples { panels.append((sample.name, try await panel(sample))) }
        return AnyView(HStack(alignment: .top, spacing: Spacing.wide) {
            ForEach(panels, id: \.0) { name, panel in
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    Text(name).font(.caption).foregroundStyle(.secondary)
                    panel
                        .frame(width: widths[0])
                        .frame(maxHeight: .infinity, alignment: .top)
                        .overlay { Rectangle().strokeBorder(Stroke.hairlineColor, lineWidth: Stroke.hairline) }
                }
            }
        }
        .padding(Spacing.large)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .detailBackground())
    }

    private static func panel(_ sample: Sample) async throws -> AnyView {
        let desk = WatchmanBlockDesk { _ in sample.result }
        let card = WatchmanBlockDesk.Card(block: sample.block ?? other(4, "Connect the test share.", buttons: [.done]),
                                          target: sample.target)
        await sample.presses(desk, card)
        if sample.details {
            return AnyView(WatchmanBlockCard(card: card, desk: desk, links: .init(), calendar: utc, now: since,
                                             showsDetails: true).padding(Spacing.regular))
        }
        let progress = try progress(holding: sample.block, target: sample.target)
        let snapshot = WatchmanSessionSnapshot(
            panel: WatchmanGoalPanel(session: 42, workbenchID: 1, targetID: 120,
                                     goal: "Export recordings to the company storage", criteria: []),
            decisions: WatchmanDecisions())
        let model = WatchmanSessionViewModel(sessionID: 42, deps: .init(
            read: { _ in snapshot }, progress: { _, _, _ in .success(progress) }, ok: { _ in nil }, correct: { _ in },
            now: { since }, calendar: utc))
        await model.load()
        await model.readProgress()
        await model.open(.task(sample.target))?.value
        return AnyView(WatchmanSidePanel(model: model, actions: WatchmanSessionActions(blocks: desk), state: .unarmed))
    }

    /// 46 tasks, the opened one held by `block`; nil: it is coded again.
    private static func progress(holding block: WatchmanBlock?, target: Int64) throws -> WatchmanProgress {
        let items: [[String: Any]] = (1...46).map { index in
            let id = Int64(1000 + index)
            var item: [String: Any] = [
                "target_id": id, "stage": id == target ? "code" : "plan", "blocked": id == target && block != nil,
                "title": index == 6 ? "One-week trial run" : index == 31 ? "Release checklist" : "Export task \(index)"
            ]
            if id == target, let block { item["block"] = json(block) }
            return item
        }
        let reply: [String: Any] = [
            "target_id": 120, "met": 0, "total": 0, "merged": 0, "tasks": 46, "running": 1, "rounds_today": 0,
            "decisions": 0, "corrections": 0, "items": items, "timeline": [[String: Any]]()
        ]
        return try JSONDecoder().decode(WatchmanProgress.self, from: JSONSerialization.data(withJSONObject: reply))
    }

    private static func json(_ block: WatchmanBlock) -> [String: Any] {
        ["row": block.row, "needs_owner": block.needsOwner, "lines": block.lines, "note": block.note,
         "buttons": block.buttons.map(\.rawValue), "prefill": block.prefill, "item_id": block.itemID, "ask_id": block.askID,
         "command": block.command, "show_command": block.showCommand, "reason": block.reason,
         "since": "2026-12-10T00:35:00Z", "agent_words": block.agentWords]
    }

    /// A long command with a hidden character, and an agent that wrote a lot.
    private static var long: Sample {
        Sample(name: "Long, Details open", block: longBlock(shows: false), details: true)
    }

    private static var longStep: Sample { Sample(name: "Long, no plain question", block: longBlock(shows: true)) }

    private static func longBlock(shows: Bool) -> WatchmanBlock {
        let command = "rsync --archive --delete-after --exclude '*.tmp' /Volumes/share/trial-export/recordings/2026-12/ "
            + "backup@example.com:/srv/acme/exports/trial/\u{202E}daily && rm -r /Volumes/share/trial-export/recordings/2026-12"
        return WatchmanBlock(
            row: 1, lines: [shows ? "Run this command?" : trial], buttons: [.allow, .deny], itemID: 31, command: command,
            showCommand: shows, reason: "Stopped at 00:35: a delete outside the project", since: since,
            agentWords: "The old export takes the space the trial needs. I copied last week's recordings to the backup first, "
                + "checked the sizes, and nothing else reads this folder, so it can go before the next run starts tonight.")
    }

    /// A press failed and the read after it brought another question, or no block at all.
    private static var failedShots: [Sample] {
        let ended = "The agent's session has ended. A new one will ask again."
        return [
            Sample(name: "Failed, the session ended", block: stop(trial, note: ended, buttons: [.startAgain, .deny]),
                   result: .failed("the database is busy"), presses: allowOnTheOldQuestion),
            Sample(name: "Failed, another question", block: other(4, "Sign in to the company storage on this Mac.",
                                                                  buttons: [.done, .cant]),
                   result: .failed("the database is busy"), presses: allowOnTheOldQuestion),
            Sample(name: "Failed, nothing holds it", result: .failed("the database is busy"), presses: ask(.done)),
            Sample(name: "The agent did not start", result: .done(told: false), presses: failToStart)
        ]
    }

    private static func failToStart(_ desk: WatchmanBlockDesk, _ card: WatchmanBlockDesk.Card) async {
        let ended = WatchmanBlock(row: 5, key: "k5", lines: ["#6 is finished. Go on?"], buttons: [.startAgain], startVerb: "go-on")
        await desk.press(.startAgain, on: .init(block: ended, target: card.target), reread: { nil }, start: {
            "claude is not installed"
        })
    }

    private static func allowOnTheOldQuestion(_ desk: WatchmanBlockDesk, _ card: WatchmanBlockDesk.Card) async {
        await allowTwice(desk, .init(block: stop(trial), target: card.target))
    }

    /// The board's card while Go is asked for the first time, beside the one that comes.
    private static func boardReading() -> AnyView {
        let desk = WatchmanBlockDesk { _ in .settled }
        let step = other(4, "Sign in to the test account.", buttons: [.done, .cant])
        return AnyView(HStack(alignment: .top, spacing: Spacing.wide) {
            ForEach([true, false], id: \.self) { isLoading in
                WorkbenchTargetHoldView(shown: isLoading ? .loading : .block(step), target: 6, desk: desk, links: .init())
                    .frame(width: 330)
                    .overlay(alignment: .bottom) { Rectangle().fill(Stroke.hairlineColor).frame(height: Stroke.hairline) }
            }
        }
        .padding(Spacing.large)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .detailBackground())
    }

    /// The board's side panel on a blocked task.
    private static func board(_ blocks: [(String, WatchmanBlock?)], width: CGFloat = 370) async throws -> AnyView {
        var panels: [(String, AnyView)] = []
        for (name, block) in blocks { panels.append((name, try await WatchmanArmingShotFixture.blockedPanel(block))) }
        return AnyView(HStack(alignment: .top, spacing: Spacing.wide) {
            ForEach(panels, id: \.0) { name, panel in
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    Text(name).font(.caption).foregroundStyle(.secondary)
                    panel.frame(width: width).overlay { Rectangle().strokeBorder(Stroke.hairlineColor, lineWidth: Stroke.hairline) }
                }
            }
        }
        .padding(Spacing.large)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .detailBackground())
    }

    /// The held goal's row in the status list, and its detail.
    private static func heldGoal() async throws -> AnyView {
        let block = other(4, "Sign in to the company storage on this Mac.", buttons: [.done, .cant])
        let progress = try JSONDecoder().decode(WatchmanProgress.self, from: JSONSerialization.data(withJSONObject: [
            "target_id": 120, "met": 0, "total": 0, "merged": 0, "tasks": 0, "running": 0, "rounds_today": 0, "decisions": 0,
            "corrections": 0, "items": [[String: Any]](), "timeline": [[String: Any]](), "block": json(block)
        ] as [String: Any]))
        let snapshot = WatchmanSessionSnapshot(
            panel: WatchmanGoalPanel(session: 42, workbenchID: 1, targetID: 120,
                                     goal: "Export recordings to the company storage", criteria: []),
            decisions: WatchmanDecisions())
        var panels: [AnyView] = []
        for opened in [false, true] {
            let model = WatchmanSessionViewModel(sessionID: 42, deps: .init(
                read: { _ in snapshot }, progress: { _, _, _ in .success(progress) }, ok: { _ in nil }, correct: { _ in },
                now: { since }, calendar: utc))
            await model.load()
            await model.readProgress()
            if opened { await model.open(.task(120))?.value }
            let desk = WatchmanBlockDesk { _ in .done(told: true) }
            panels.append(AnyView(WatchmanSidePanel(model: model, actions: WatchmanSessionActions(blocks: desk), state: .unarmed)))
        }
        return AnyView(HStack(alignment: .top, spacing: Spacing.wide) {
            ForEach(panels.indices, id: \.self) { panels[$0].frame(width: 280) }
        }
        .padding(Spacing.large)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .detailBackground())
    }

    /// The journal: a stop, a merge that cannot be read, one whose session ended, and a stop without a key (as before).
    private static func journal(pressed: Bool) async throws -> AnyView {
        func item(_ id: Int64, _ text: String, pull: String = "", key: Bool = true, ended: Bool = false) -> WatchmanItem {
            WatchmanItem(id: id, sessionID: 5, targetID: 1006, kind: "guard", outcome: "parked",
                         question: "delete_outside — Bash: \(text)", parkReason: "delete_outside", createdAt: since,
                         hasGuardKey: key, guardText: text, mergePR: pull, sessionEnded: ended)
        }
        let model = WatchmanJournalViewModel(read: { throw CancellationError() }, now: { since }, calendar: utc)
        model.blocks = WatchmanBlockDesk { _ in .done(told: true) }
        model.apply(.success(.init(nights: [WatchmanNight(date: WatchmanNight.start(of: since, calendar: utc), waiting: [
            item(31, "rm -r /Volumes/share/trial-export"),
            item(32, "gh pr merge 48", pull: #"{"number":48,"head":"","error":"GitHub does not answer"}"#),
            item(33, "git push origin main", ended: true),
            item(34, "git push --force", key: false)
        ])], deciding: [])))
        // Go's question for the first one; the others show what stands until it is read.
        model.readStopQuestions = { _ in [31: stop(trial)] }
        await model.loadStopQuestions()
        if pressed, let desk = model.blocks, let cards = model.page?.waiting.compactMap(\.stop) {
            await desk.press(.allow, on: cards[0]) { nil }
            await desk.press(.deny, on: cards[1]) { nil }
        }
        return AnyView(WatchmanJournalContent(model: model, scrolls: false).detailBackground())
    }
}
