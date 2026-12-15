import ChatUI
import Foundation
import GRDB
import Observation
import WatchtowerCore
import WatchtowerInterface

/// The model pick of a Watchman goal chat (#3014 D-M3, D11): Auto, or one provider whose transport runs the tool child
/// (the catalog's `cli` kind, Go's `providers.RunsChild`) at its strong tier. Auto stores provider and model as NULL.
///
/// A pick writes `chat.set_model` at once, as the code question's pill does (`CodeQuestionSurface.setModelChoice`).
/// The pill shows what the chat's row holds: it reads the row again on each look at the chat (`WatchmanChat.follow`),
/// so a pick made on the phone (the hub's `tune_turn` `routing`) shows here too. The writers never read before they
/// write: the last write wins. A turn reads the pick once, at its start, so a pick made while a turn runs applies to
/// the next turn. A pick that could not be stored keeps the old pick shown, with the failure's line. While a pick is
/// being stored the chat starts no turn (`WatchmanChatSurface.spec`'s `holdsTurns`), so none runs on the old pick.
///
/// The organization's policy (`AllowedAIProviders`) filters the menu as Go filters the main chat's providers; a stored
/// pick the policy or the catalog no longer offers shows as Auto, as Go runs that turn Auto (`chatstore.OffersPick`).
@MainActor
@Observable
final class WatchmanModelPill {
    struct Pick: Equatable {
        /// nil: Auto (the configured provider, with its fallback).
        var provider: String?
        var model: String?

        static let auto = Self()
    }

    static let autoLabel = "Auto"
    static let failedPrefix = "Couldn't change the model: "
    /// Under the pill when the provider the next turn runs on has no tool child: Go answers that turn draft-only.
    static let noTools = "Changes to the goal need Claude or Codex — pick one below"

    private(set) var pick = Pick.auto
    /// A pick is being written; the pill takes no other until it is done.
    private(set) var storing = false
    /// Why the last pick was not stored; cleared by the next stored pick, or a read that finds another one.
    private(set) var error: String?

    @ObservationIgnored private let conversationID: Int64
    @ObservationIgnored private let dbPool: DatabasePool
    @ObservationIgnored private let writes: ChatWrites
    @ObservationIgnored private let catalog: AIModelCatalog
    /// The organization's policy for a provider id (`ManagedPolicy.providerAllowed`).
    @ObservationIgnored private let allowed: @MainActor (String) -> Bool
    /// The configured provider (`ai.provider`), which an Auto turn runs on.
    @ObservationIgnored private let configured: @MainActor () -> String
    /// Bumped by every read and every stored pick: a read whose number is no longer the newest is dropped, so a read
    /// begun before a pick was stored never shows the older value after it.
    @ObservationIgnored private var generation = 0
    /// Runs when a pick's write ended, stored or not: the chat lets the turns it held start (`turnsReleased`).
    @ObservationIgnored var onSettled: (@MainActor () -> Void)?

    init(
        conversationID: Int64,
        dbPool: DatabasePool,
        writes: ChatWrites,
        catalog: AIModelCatalog = .shared,
        allowed: @escaping @MainActor (String) -> Bool = { _ in true },
        configured: @escaping @MainActor () -> String = { Constants.aiProviderID() }
    ) {
        self.conversationID = conversationID
        self.dbPool = dbPool
        self.writes = writes
        self.catalog = catalog
        self.allowed = allowed
        self.configured = configured
    }

    /// Auto, then each provider the policy allows that runs the tool child, in the catalog's order. Before the
    /// catalog loads: Auto alone.
    var menu: [ChatRoutingMenuSection] {
        let runtimes = catalog.providers.filter { allowed($0.id) && catalog.isKnownCLI($0.id) }
        return [ChatRoutingMenuSection(
            title: nil,
            items: [ChatRoutingMenuItem(label: Self.autoLabel, pick: .automatic)]
                + runtimes.map { ChatRoutingMenuItem(label: $0.displayName, pick: .provider($0.id)) })]
    }

    /// The stored pick's provider when it is still offered (the policy allows it, and the catalog, once loaded, has
    /// it as a tool runtime); nil: the turn runs Auto.
    private var pickedProvider: String? {
        guard let provider = pick.provider, allowed(provider),
              !catalog.isLoaded || catalog.isKnownCLI(provider) else { return nil }
        return provider
    }

    /// The provider the next turn runs on: the offered pick, else the configured one. The composer's attachment
    /// controls and the no-tools line read it; argv never carries it (CHAT-04).
    var effectiveProvider: String { pickedProvider ?? configured() }

    /// The stored pick; Auto for a provider no longer offered (Go runs that turn Auto).
    var label: String {
        guard let provider = pickedProvider else { return Self.autoLabel }
        let name = catalog.displayName(provider)
        guard let model = pick.model, !model.isEmpty else { return name }
        return "\(name) · \(model)"
    }

    /// `noTools` when the provider the next turn runs on has no tool child, once the catalog is read (Go drops
    /// `--tools chat` for that turn and answers draft-only, `applyModelPick`).
    var toolsLine: String? {
        guard catalog.isLoaded, !catalog.isKnownCLI(effectiveProvider) else { return nil }
        return Self.noTools
    }

    /// Reads the chat's stored pick.
    func read() async {
        generation += 1
        let number = generation
        let conversationID = conversationID
        do {
            let row = try await dbPool.read { try ChatConversationQueries.fetchByID($0, id: conversationID) }
            guard number == generation, let row else { return }
            let provider = row.provider.flatMap { $0.isEmpty ? nil : $0 }
            let read = Pick(provider: provider, model: provider == nil ? nil : row.model.flatMap { $0.isEmpty ? nil : $0 })
            if read != pick {
                pick = read
                // The line told of a pick the chat no longer holds.
                error = nil
            }
        } catch {
            // The pill keeps what it showed; the next look reads again.
            NSLog("WatchmanModelPill: reading the pick of %lld: %@", conversationID, error.localizedDescription)
        }
    }

    /// Stores `item` as the chat's pick. A model item is never offered here (a provider runs at its strong tier).
    func pick(_ item: ChatRoutingMenuItem) async {
        let wanted: Pick
        switch item.pick {
        case .automatic: wanted = .auto
        case .provider(let id): wanted = Pick(provider: id, model: nil)
        case .model: return
        }
        guard !storing else { return }
        storing = true
        defer {
            storing = false
            onSettled?()
        }
        let conversationID = conversationID
        do {
            let _: ChatDone = try await writes.perform(.chatSetModel) {
                ChatSetModelRequest(requestID: $0, conversationID: conversationID, provider: wanted.provider ?? "")
            }
        } catch {
            NSLog("WatchmanModelPill: storing the pick of %lld: %@", conversationID, error.localizedDescription)
            self.error = Self.failedPrefix + error.localizedDescription
            return
        }
        generation += 1
        error = nil
        pick = wanted
    }
}
