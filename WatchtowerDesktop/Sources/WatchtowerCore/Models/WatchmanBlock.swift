import Foundation

/// What holds one blocked task (Go's `watchmanblock.Block`): one question or step in plain words, whether it needs the
/// owner, and the buttons that settle it (spec 2026-12-25-watchman-fewer-handoffs, part 3).
package struct WatchmanBlock: Equatable, Sendable, Decodable {
    package enum Button: String, Sendable, CaseIterable {
        case allow, deny, answer, decide, done, cant, ask, keep, send, retry, unblock
        case goOn = "go_on"
        case startAgain = "start_again"
    }

    /// The spec table's row of a stopped command; the others need no name here.
    package static let stopRow = 1

    package let row: Int
    /// Names what holds the task (Go's `Block.Key`), whatever the texts say; "" = an older CLI. A press sends it back.
    package let key: String
    package let needsOwner: Bool
    /// The question or step, a line for each action.
    package let lines: [String]
    package let note: String
    package private(set) var buttons: [Button]
    /// The `watchman block` verb that ends the block before Start the agent again starts anybody; "" = none.
    package let startVerb: String
    /// The note Don't allow… starts with.
    package let prefill: String
    /// 0 = none, as `askID`.
    package let itemID: Int64
    package let askID: Int64
    /// The stopped command, redacted; `showCommand`: it stands under the question, not in Details.
    package let command: String
    package let showCommand: Bool
    package let reason: String
    package let since: Date?
    package let agentWords: String

    package init(
        row: Int,
        key: String = "",
        needsOwner: Bool = true,
        lines: [String],
        note: String = "",
        buttons: [Button] = [],
        startVerb: String = "",
        prefill: String = "",
        itemID: Int64 = 0,
        askID: Int64 = 0,
        command: String = "",
        showCommand: Bool = false,
        reason: String = "",
        since: Date? = nil,
        agentWords: String = ""
    ) {
        self.row = row
        self.key = key
        self.needsOwner = needsOwner
        self.lines = lines
        self.note = note
        self.buttons = buttons
        self.startVerb = startVerb
        self.prefill = prefill
        self.itemID = itemID
        self.askID = askID
        self.command = command
        self.showCommand = showCommand
        self.reason = reason
        self.since = since
        self.agentWords = agentWords
    }

    private enum CodingKeys: String, CodingKey {
        case row, key, lines, note, buttons, prefill, command, reason, since
        case needsOwner = "needs_owner", itemID = "item_id", askID = "ask_id"
        case showCommand = "show_command", agentWords = "agent_words", startVerb = "start_verb"
    }

    /// A button this build does not know is dropped, and logged.
    package init(from decoder: Decoder) throws {
        let box = try decoder.container(keyedBy: CodingKeys.self)
        func text(_ key: CodingKeys) throws -> String { try box.decodeIfPresent(String.self, forKey: key) ?? "" }
        self.init(
            row: try box.decode(Int.self, forKey: .row),
            key: try text(.key),
            needsOwner: try box.decode(Bool.self, forKey: .needsOwner),
            lines: try box.decode([String].self, forKey: .lines),
            note: try text(.note),
            buttons: (try box.decodeIfPresent([String].self, forKey: .buttons) ?? []).compactMap(Self.button),
            startVerb: try text(.startVerb),
            prefill: try text(.prefill),
            itemID: try box.decodeIfPresent(Int64.self, forKey: .itemID) ?? 0,
            askID: try box.decodeIfPresent(Int64.self, forKey: .askID) ?? 0,
            command: try text(.command),
            showCommand: try box.decodeIfPresent(Bool.self, forKey: .showCommand) ?? false,
            reason: try text(.reason),
            since: AutomationDates.parse(try text(.since)),
            agentWords: try text(.agentWords))
    }

    private static func button(_ name: String) -> Button? {
        let known = Button(rawValue: name)
        if known == nil { NSLog("WatchmanBlock: no button is known as %@", name) }
        return known
    }

    /// The block under `key`; nil when it is absent, and logged when it does not read: the progress around it stays,
    /// and the task shows as blocked with no question.
    static func read<Key: CodingKey>(_ box: KeyedDecodingContainer<Key>, _ key: Key) -> Self? {
        do {
            return try box.decodeIfPresent(Self.self, forKey: key)
        } catch {
            NSLog("WatchmanBlock: a block of the progress does not read: %@", String(describing: error))
            return nil
        }
    }

    /// A blocked task whose block did not read: that is no silence of the agent, and no dead end either (Unblock
    /// anyway… is in its Details).
    package static let unread = Self(row: 6, lines: [WatchmanSessionCopy.blockUnreadable])

    /// The block asks the same thing as `other`: a press begun on one still means the other. The buttons change without
    /// the question when the session ends.
    package func asksTheSame(as other: Self) -> Bool { isSameQuestion(as: other) && buttons == other.buttons }

    /// The same question, whatever its buttons are now. The key says so; a stopped command must also read the same,
    /// since a yes covers what was on screen. What only says more (the note, the reason, the agent's words) may differ.
    package func isSameQuestion(as other: Self) -> Bool {
        if !key.isEmpty, !other.key.isEmpty {
            return key == other.key && (row != Self.stopRow || lines == other.lines && command == other.command)
        }
        return row == other.row && lines == other.lines && itemID == other.itemID
            && askID == other.askID && command == other.command && since == other.since
    }

    /// The block of `target` in the reply of `watchman block show <target>… --json`: nil when it is left out (nothing
    /// holds it), `unread` when it is there and does not read.
    package static func held(_ reply: Data, target: Int64) throws -> Self? {
        struct Row: Decodable {
            let target: Int64
            let block: WatchmanBlock?
            enum CodingKeys: String, CodingKey { case target, block }
            init(from decoder: Decoder) throws {
                let box = try decoder.container(keyedBy: CodingKeys.self)
                target = try box.decode(Int64.self, forKey: .target)
                block = WatchmanBlock.read(box, .block)
            }
        }
        struct Reply: Decodable { let blocks: [Row] }
        let row = try JSONDecoder().decode(Reply.self, from: reply).blocks.first { $0.target == target }
        return row.map { $0.block ?? .unread }
    }

    // MARK: - The journal's row

    /// `watchman guard show <item>… --json`: Go's block of each stop that can still be answered. One that does not read
    /// is left out, as Go leaves out a settled or unknown item.
    package static func shown(_ reply: Data) throws -> [Int64: Self] {
        struct Row: Decodable {
            let item: Int64
            let block: WatchmanBlock?
            enum CodingKeys: String, CodingKey { case item, block }
            init(from decoder: Decoder) throws {
                let box = try decoder.container(keyedBy: CodingKeys.self)
                item = try box.decode(Int64.self, forKey: .item)
                block = WatchmanBlock.read(box, .block)
            }
        }
        struct Reply: Decodable { let blocks: [Row] }
        let rows = try JSONDecoder().decode(Reply.self, from: reply).blocks
        // A block of another item would let a press answer that one.
        return Dictionary(rows.compactMap { row in
            row.block.flatMap { $0.row == stopRow && $0.itemID == row.item ? (row.item, $0) : nil }
        }) { $1 }
    }

    /// The pull request of a stopped merge (`watchman_items.merge_pr`, Go's `db.GuardPR`).
    private struct PullRequest: Decodable {
        var number: Int64?
        var head: String?
        var error: String?
        var moved: Bool? // swiftlint:disable:this discouraged_optional_boolean
        var baseMoved: Bool? // swiftlint:disable:this discouraged_optional_boolean
        var base: String?
        // The name the repository gives its default branch.
        var `default`: String?

        private enum CodingKeys: String, CodingKey { case number, head, error, moved, baseMoved = "base_moved", base, `default` }
    }

    /// Any other tool's stored call (Go's `watchman.GuardCheckedCall`).
    private struct StoredCall: Decodable {
        let tool: String
        let call: String
    }

    /// The same block for a stop of no task: there is nothing to start the agent on.
    package func withoutStartAgain() -> Self {
        var block = self
        block.buttons.removeAll { $0 == .startAgain }
        return block
    }

    /// A stopped command that waits for the owner in the journal; nil when it cannot be answered (it has no key or no
    /// text) or does not wait. It stands until Go's own question is read (`shown`), or when that read failed: the spec's
    /// question for a command with no plain one, with the command under it. Without a stored head a merge has no Allow.
    package init?(stopped item: WatchmanItem) {
        guard item.isGuard, item.waitsForOwner, item.hasGuardKey, !item.guardText.isEmpty else { return nil }
        var command = item.guardText
        if let stored = try? JSONDecoder().decode(StoredCall.self, from: Data(command.utf8)), !stored.tool.isEmpty {
            command = stored.tool == "Bash" ? stored.call : "\(stored.tool): \(stored.call)"
        }
        var line = WatchmanSessionCopy.runThisCommand
        var note = ""
        var prefill = ""
        var buttons: [Button] = [.allow, .deny]
        if item.mergePR.isEmpty {
            // Go stores no pull request for a merge it cannot read, and refuses a yes to one.
            if item.guardText.localizedCaseInsensitiveContains("merge") { buttons = [.deny] }
        } else {
            // One that does not read names no pull request, as in Go: there is no Allow then.
            let pull = try? JSONDecoder().decode(PullRequest.self, from: Data(item.mergePR.utf8))
            let number = pull?.number ?? 0
            if number <= 0 {
                (line, prefill, buttons) = (WatchmanSessionCopy.noPullRequest, WatchmanSessionCopy.namePullRequest, [.deny])
            } else if let error = pull?.error, !error.isEmpty, pull?.head?.isEmpty != false {
                (note, buttons) = (WatchmanSessionCopy.pullRequestUnread(number, error), [.retry, .deny])
            } else if pull?.head?.isEmpty != false {
                (note, buttons) = (WatchmanSessionCopy.readingPullRequest, [.deny])
            } else if pull?.moved == true, pull?.baseMoved != true, pull?.base == pull?.default {
                line = WatchmanSessionCopy.pullRequestMoved(number)
            }
        }
        if item.sessionEnded, buttons.first == .allow {
            // A pass belongs to one session.
            buttons = item.targetID > 0 ? [.startAgain, .deny] : [.deny]
            note = WatchmanSessionCopy.sessionEndedNote
        }
        self.init(row: Self.stopRow, lines: [line], note: note, buttons: buttons, prefill: prefill, itemID: item.id,
                  command: command, showCommand: true, reason: WatchmanJournalCopy.waitingReason(item))
    }
}
