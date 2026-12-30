import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface

@MainActor
@Observable
final class InboxLearnedRulesViewModel {
    var mutes: [InboxLearnedRule] = []   // weight < 0
    var boosts: [InboxLearnedRule] = []  // weight > 0

    /// The Inbox setup as last read; nil before that and while it can't be read.
    private var inbox: InboxSetupGetResponse?
    /// Why the Inbox rules can't be read; Mutes and Boosts are not affected.
    private(set) var inboxError: String?
    /// Why the last press on an Inbox rule's trash removed nothing.
    private(set) var inboxNote: String?
    private(set) var isReadingInbox = false

    private let queries: InboxLearnedRulesQueries
    @ObservationIgnored private let tower: (any InboxSetupTower)?
    @ObservationIgnored private let onInboxChange: () async -> Void
    @ObservationIgnored private var inboxReads = 0
    /// The reads up to this one leave `inboxNote`; a later one that works takes it away.
    @ObservationIgnored private var noteReads = 0
    /// The note speaks of a list not read yet, so the read that brings it leaves the note.
    @ObservationIgnored private var noteAwaitsList = false

    /// `tower`: the Inbox setup of `db`'s workspace; nil hides the Inbox
    /// section. `onInboxChange` runs when the setup is another one than before.
    init(db: DatabasePool, tower: (any InboxSetupTower)? = nil, onInboxChange: @escaping () async -> Void = {}) {
        self.queries = InboxLearnedRulesQueries(dbPool: db)
        self.tower = tower
        self.onInboxChange = onInboxChange
    }

    func load() async {
        let all = (try? queries.listAll()) ?? []
        mutes = all.filter { $0.weight < 0 }
        boosts = all.filter { $0.weight > 0 }
    }

    /// A removal that failed, shown over the list (board #670: no more `try?`).
    var errorMessage: String?
    /// An add that failed, shown in the add sheet (which stays open over it).
    var addError: String?
    /// One write per rule at a time; its controls wait meanwhile.
    let pendingWrites = PendingWrites()

    /// True once stored; a failure keeps the sheet's input and says why.
    @discardableResult
    func addRule(ruleType: String, scopeKey: String, weight: Double) async -> Bool {
        let queries = queries
        let stored = await pendingWrites.run("add") { () -> Bool in
            do {
                try await queries.upsertManual(ruleType: ruleType, scopeKey: scopeKey, weight: weight)
                addError = nil
                return true
            } catch {
                addError = "Couldn't save the rule: \(error.localizedDescription)"
                return false
            }
        } ?? false
        if stored { await load() }
        return stored
    }

    /// A rule's pending-write key: its type and scope (its row id may be nil).
    static func key(_ rule: InboxLearnedRule) -> String {
        "\(rule.ruleType)|\(rule.scopeKey)"
    }

    func remove(_ rule: InboxLearnedRule) async {
        let queries = queries
        let removed = await pendingWrites.run(Self.key(rule)) { () -> Bool in
            do {
                try await queries.delete(ruleType: rule.ruleType, scopeKey: rule.scopeKey)
                errorMessage = nil
                return true
            } catch {
                errorMessage = "Couldn't remove the rule: \(error.localizedDescription)"
                return false
            }
        } ?? false
        if removed { await load() }
    }

    // MARK: - The Inbox rules

    private static let inboxRemoval = "inbox"

    /// Not before the setup is made or skipped, nor while its state is unknown.
    var showsInbox: Bool { inboxError != nil || inbox.map { $0.state != "new" } ?? false }
    var inboxRules: [InboxRule] { showsInbox ? inbox?.rules ?? [] : [] }
    /// One removal at a time: the next one needs the revision this one makes.
    var isRemovingInboxRule: Bool { pendingWrites.isPending(Self.inboxRemoval) }

    /// Also Try Again. Only the newest read counts: one asked for before a
    /// removal may answer after it.
    func loadInbox() async {
        guard let tower else { return }
        inboxReads += 1
        let number = inboxReads
        isReadingInbox = true
        // Its own task: a view that goes away does not turn the read into an error.
        let result = await Task { () -> Result<InboxSetupGetResponse, any Error> in
            do { return .success(try await tower.get()) } catch { return .failure(error) }
        }.value
        guard number == inboxReads else { return }
        isReadingInbox = false
        switch result {
        case .success(let setup):
            inbox = setup
            inboxError = nil
            if noteAwaitsList {
                noteAwaitsList = false
                noteReads = number
            } else if number > noteReads {
                inboxNote = nil
            }
        case .failure(let error):
            inbox = nil
            inboxError = error.localizedDescription
        }
    }

    /// Saves the list as read without `rule`. The state is always "rules":
    /// a save as "skipped" leaves the rules alone. The revision is the one
    /// read, so a change made elsewhere is refused, never written over.
    func removeInboxRule(_ rule: InboxRule) async {
        guard let tower else { return }
        let changed = await pendingWrites.run(Self.inboxRemoval) { () -> Bool in
            guard let inbox, let index = inbox.rules.firstIndex(of: rule) else { return false }
            var rest = inbox.rules
            rest.remove(at: index)
            inboxNote = nil
            noteAwaitsList = false
            do {
                try await tower.save(state: "rules", words: inbox.words, revision: inbox.revision, rules: rest)
            } catch {
                guard (error as? TowerWriteError)?.code == .changed else {
                    inboxNote = error.localizedDescription
                    noteReads = inboxReads
                    return false
                }
                noteAwaitsList = true
                inboxNote = "The rules changed meanwhile. Look again."
            }
            await loadInbox()
            return true
        } ?? false
        if changed { await onInboxChange() }
    }
}
