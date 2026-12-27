import ChatWire
import Foundation
import Observation

/// One entry of the routing pill's menu.
public struct ChatRoutingMenuItem: Equatable, Sendable, Identifiable {
    public enum Pick: Equatable, Sendable {
        /// Preferred + reserve, the provider's automatic model.
        case automatic
        /// Only this provider (its model goes back to Auto).
        case provider(String)
        /// This model of the current provider ("" = Auto).
        case model(String)
    }

    public let label: String
    public let pick: Pick
    public var id: String {
        switch pick {
        case .automatic: "automatic"
        case .provider(let id): "provider:" + id
        case .model(let model): "model:" + model
        }
    }

    public init(label: String, pick: Pick) {
        self.label = label
        self.pick = pick
    }
}

/// One section of the routing pill's menu; nil title: no section header.
public struct ChatRoutingMenuSection: Equatable, Sendable, Identifiable {
    public let title: String?
    public let items: [ChatRoutingMenuItem]
    public var id: String { title ?? "" }

    public init(title: String?, items: [ChatRoutingMenuItem]) {
        self.title = title
        self.items = items
    }
}

/// The main chat's routing pill on the Mac and the phone (#1822 T17, ask #1411): which provider and model the next turn
/// asks for, the lines and fallback card under it (`ChatRoutingPresentation`), and **Use preferred**. A pick only sets
/// the next turn's routing (`ChatComposerModel.routing`); nothing is written until a turn starts. A saved chat shows its
/// own routing until a pick; a new chat shows the landing's pick. The one write is `chat_manage use_preferred`.
@MainActor
@Observable
public final class ChatRoutingModel {
    public static let automaticLabel = ProviderFallbackPreview.chatPolicyAutomatic + " · Auto"
    public static let usePreferredFailed = "Couldn't change provider choice: "
    public static let autoModel = "Auto"

    /// The pick of a routing: automatic, or one provider with a model ("" = Auto).
    struct Pick: Equatable {
        var automatic: Bool
        var provider: String
        var model: String

        static let automatic = Self(automatic: true, provider: "", model: "")

        init(automatic: Bool, provider: String, model: String) {
            self.automatic = automatic
            self.provider = provider
            self.model = model
        }

        init(_ routing: ChatRouting) {
            self.init(automatic: routing.mode != "pinned", provider: routing.provider ?? "", model: routing.model ?? "")
        }

        var routing: ChatRouting {
            automatic ? ChatRouting(mode: "auto")
                : ChatRouting(mode: "pinned", provider: provider, model: model.isEmpty ? nil : model)
        }
    }

    @ObservationIgnored private let client: any ChatClient
    @ObservationIgnored private let composerSource: () -> ChatComposerModel
    @ObservationIgnored private let onRefresh: (() async -> Void)?

    /// What the pill offers; nil: no pill (no list yet on the phone).
    public var catalog: ChatRoutingCatalog?
    /// The preferred provider before the status names one (the Mac's `ai.provider`).
    public var configuredPreferred: String?
    /// Why the last **Use preferred** did not apply.
    public private(set) var notice: String?

    public init(client: any ChatClient, composer: @escaping () -> ChatComposerModel, onRefresh: (() async -> Void)? = nil) {
        self.client = client
        self.composerSource = composer
        self.onRefresh = onRefresh
    }

    var composer: ChatComposerModel { composerSource() }

    // MARK: - State

    /// The provider automatic routing heads: the status's, else the configured one, else the catalog's first.
    public var preferredProvider: String { knownPreferred ?? catalog?.providers.first?.id ?? "" }

    /// The preferred provider the status or the configuration names; nil: only a guess is left.
    private var knownPreferred: String? {
        if let named = catalog?.status?.preferredProvider, !named.isEmpty { return named }
        if let configuredPreferred, !configuredPreferred.isEmpty { return configuredPreferred }
        return nil
    }

    private var savedConversation: ChatFeed.Conversation? {
        let conversation = composer.conversation
        guard let id = conversation.conversationID, let saved = conversation.feed?.conversation, saved.id == id else { return nil }
        return saved
    }

    /// The pick the composer carries for its next turn (a pick lives as long as the composer that shows its chat),
    /// else the saved chat's own routing, else automatic.
    private var current: Pick {
        if let routing = composer.routing { return resolved(Pick(routing)) }
        if let saved = savedConversation { return resolved(Pick(saved.routing)) }
        return resolved(.automatic)
    }

    /// An automatic pick names the preferred provider.
    private func resolved(_ pick: Pick) -> Pick {
        pick.automatic ? Pick(automatic: true, provider: preferredProvider, model: "") : pick
    }

    public var automatic: Bool { current.automatic }
    public var provider: String { current.provider }
    /// The pinned model; "" = Auto.
    public var model: String { current.model }

    /// The routing the next turn asks for.
    public var request: ChatRouting { current.routing }

    /// A turn runs or a send is on its way: the pill and the card's action are off.
    public var isBusy: Bool { composer.conversation.isTurnRunning || composer.isSending }
    /// The engine can be reached: **Use preferred** needs it; a pick does not (it goes with the queued send).
    public var isReachable: Bool { composer.conversation.reachability == .connected }

    /// Whether the pill shows (a catalog to offer).
    public var showsPill: Bool { catalog != nil }

    public func displayName(_ id: String) -> String { catalog?.provider(id)?.displayName ?? id }

    /// R1: "Preferred + reserve · Auto", "Only <Provider> · <model>" or "Only <Provider> · Auto".
    public var label: String {
        Self.label(automatic: automatic, providerName: displayName(provider), model: model)
    }

    /// R2: the automatic choice, a Provider section and a Model section.
    public var menu: [ChatRoutingMenuSection] {
        var ids = catalog?.providers.map(\.id) ?? []
        if !provider.isEmpty, !ids.contains(provider) { ids.append(provider) }
        return Self.menu(automatic: true, providers: ids.map { ($0, displayName($0)) },
                         models: catalog?.provider(provider)?.models ?? [])
    }

    /// `menu` for a chat's title (the phone). Empty with no provider to pin: a failed read of the hub's providers leaves
    /// none, and the hub refuses a pin without one. A pinned model the list no longer has gets a line of its own, so
    /// the present choice has a name; picking it changes nothing.
    var titleMenu: [ChatRoutingMenuSection] {
        guard showsPill, !provider.isEmpty else { return [] }
        let model = model
        guard !model.isEmpty, let last = menu.last, !last.items.contains(where: { $0.pick == .model(model) }) else { return menu }
        let missing = ChatRoutingMenuItem(label: model, pick: .model(model))
        return menu.dropLast() + [ChatRoutingMenuSection(title: last.title, items: last.items + [missing])]
    }

    /// The capability row of the provider the chat runs (or would run) on; nil when the catalog's rows are not the
    /// transport table's.
    /// main's rule: the actual provider's row only while an automatic chat (fallback not off) runs on the preferred
    /// provider's reserve; otherwise the row of the provider the next turn asks for (the pick, the pin or the
    /// preferred), so a pick moves the attach gating and the capability line at once.
    public var capabilities: ChatProviderCaps? {
        guard let catalog, catalog.capabilitiesKnown else { return nil }
        let pick = current
        let actual = savedConversation?.actualProvider ?? ""
        let onReserve = pick.automatic && catalog.status?.enabled != false && !actual.isEmpty
            && actual == catalog.provider(preferredProvider)?.reservePeer
        return catalog.provider(onReserve ? actual : pick.provider)?.caps
    }

    /// R5–R8: the actual line, what the provider lacks, the fallback card and the claude.ai-tools notice.
    public var presentation: ChatRoutingPresentation? {
        guard let catalog else { return nil }
        let saved = savedConversation
        let actual = saved?.actualProvider ?? ""
        let actualModel = saved?.actualModel ?? ""
        let pick = current
        return ChatRoutingPresentation(
            pair: catalog.pair(preferred: pick.automatic ? preferredProvider : pick.provider),
            automatic: pick.automatic,
            actualProvider: actual.isEmpty ? nil : actual,
            actualModel: actualModel.isEmpty ? nil : actualModel,
            reason: saved?.routingReason,
            health: catalog.status,
            busy: isBusy || !isReachable,
            actualDisplayName: actual.isEmpty ? nil : catalog.provider(actual)?.displayName,
            capabilities: capabilities
        )
    }

    /// The provider the saved chat's own routing asks for (automatic: the preferred one); nil: not known, so nothing
    /// may be said about the reply. A pick for the next turn is not read: it says nothing about the last reply.
    var askedProvider: String? {
        guard let saved = savedConversation, saved.routing.mode == "pinned" else { return knownPreferred }
        return saved.routing.provider.flatMap { $0.isEmpty ? nil : $0 }
    }

    /// The lines over the field where the model is picked in the title (the phone, #3691): only what is off, in the
    /// accessory's order. Empty: nothing shows. A pinned choice alone is not off, and the fallback card names the
    /// provider that answers, so neither adds a line.
    var phoneLines: [ChatRoutingLine] {
        guard let catalog, let presentation else { return [] }
        let state = presentation.preview?.state
        var lines: [ChatRoutingLine] = []
        if let actual = presentation.actual, let asked = askedProvider, presentation.actualProvider != asked,
           state != .fallback, state != .recovered { lines.append(.actual(actual)) }
        if let missing = presentation.missingCapabilities { lines.append(.missing(missing)) }
        if let line = presentation.builtinsUnavailableLine { lines.append(.builtinsUnavailable(line)) }
        if let state, state != .pinned { lines.append(.fallback) }
        if let error = catalog.statusError { lines.append(.statusError(error)) }
        if let notice { lines.append(.notice(notice)) }
        return lines
    }

    /// Whether `item` is the present choice: the automatic one, or the pinned provider and its model.
    func isCurrent(_ item: ChatRoutingMenuItem) -> Bool {
        let now = current
        return switch item.pick {
        case .automatic: now.automatic
        case .provider(let id): !now.automatic && id == now.provider
        case .model(let model): !now.automatic && model == now.model
        }
    }

    // MARK: - Picks

    /// Picks `item` only while the menu offers it: the list may change, or a turn may start, under an open menu.
    /// False: nothing changed.
    func pickIfOffered(_ item: ChatRoutingMenuItem) -> Bool {
        guard showsPill, !isBusy, !provider.isEmpty, menu.contains(where: { $0.items.contains(item) }) else { return false }
        pick(item)
        return true
    }

    public func pick(_ item: ChatRoutingMenuItem) {
        switch item.pick {
        case .automatic: selectAutomatic()
        case .provider(let id): selectProvider(id)
        case .model(let model): selectModel(model)
        }
    }

    /// The automatic choice. On a saved automatic chat stuck on another provider (a sticky reserve) it also clears
    /// that stickiness as main's pill did: the same `chat_manage use_preferred` as the card's **Use preferred**
    /// (`writesSettled()` awaits it). A turn's `auto` request alone never clears it, or a chat would never stay put.
    public func selectAutomatic() {
        guard !isBusy else { return }
        set(.automatic)
        guard isReachable, let id = composer.conversation.conversationID, let saved = savedConversation,
              saved.routing.mode != "pinned", !saved.actualProvider.isEmpty else { return }
        clearing = Task { await sendUsePreferred(id) }
    }

    /// The `use_preferred` an automatic pick started, if any.
    @ObservationIgnored private var clearing: Task<Void, Never>?

    /// Waits for the write an automatic pick started (tests and the shots).
    public func writesSettled() async { await clearing?.value }

    public func selectProvider(_ id: String) {
        guard !isBusy else { return }
        let now = current
        set(Pick(automatic: false, provider: id, model: id == now.provider ? now.model : ""))
    }

    public func selectModel(_ model: String) {
        guard !isBusy else { return }
        set(Pick(automatic: false, provider: current.provider, model: model))
    }

    private func set(_ pick: Pick) {
        notice = nil
        composer.routing = pick.routing
    }

    /// The fallback card's **Use preferred**: a saved chat asks the engine to route preferred + reserve again (its
    /// sticky reserve cleared, its idle session retired); the landing only turns its pick automatic.
    public func usePreferred() async {
        guard !isBusy, isReachable else { return }
        let composer = composer
        guard let id = composer.conversation.conversationID else {
            selectAutomatic()
            return
        }
        await sendUsePreferred(id)
    }

    private func sendUsePreferred(_ id: Int64) async {
        let composer = composer
        do {
            switch try await client.send(.manage(conversationID: id, op: .usePreferred, title: nil, projectID: nil)) {
            case .applied:
                if composer.conversation.conversationID == id { set(.automatic) }
            case let .refused(code, message):
                notice = Self.usePreferredFailed + message
                if code == Self.goneCode { composer.conversation.store.apply(.gone) }
            }
        } catch {
            notice = Self.usePreferredFailed + error.localizedDescription
        }
    }

    /// The refusal of a conversation that no longer exists (chat.sock and the relay alike).
    static let goneCode = "not_found"

    // MARK: - Refresh (R10)

    /// Another chat is on screen.
    public func conversationChanged() async { await onRefresh?() }
    /// The turn ended (busy went to idle).
    public func turnEnded() async { await onRefresh?() }
    /// The app became active.
    public func activated() async { await onRefresh?() }

    // MARK: - Shared builders (the code questions' pill too)

    public static func label(automatic: Bool, providerName: String, model: String) -> String {
        automatic ? automaticLabel : ProviderFallbackPreview.pinnedChoice(provider: providerName, model: model)
    }

    /// The menu: the automatic choice (when offered), "Only <Provider>" for each provider, and Auto plus the current
    /// provider's models.
    public static func menu(automatic: Bool, providers: [(id: String, name: String)], models: [String]) -> [ChatRoutingMenuSection] {
        var sections: [ChatRoutingMenuSection] = []
        if automatic {
            sections.append(ChatRoutingMenuSection(title: nil, items: [
                ChatRoutingMenuItem(label: ProviderFallbackPreview.automaticChoice, pick: .automatic)
            ]))
        }
        sections.append(ChatRoutingMenuSection(title: "Provider", items: providers.map { provider in
            ChatRoutingMenuItem(label: ProviderFallbackPreview.pinnedChoice(provider: provider.name), pick: .provider(provider.id))
        }))
        sections.append(ChatRoutingMenuSection(title: "Model", items: [ChatRoutingMenuItem(label: autoModel, pick: .model(""))]
            + models.reduce(into: [String]()) { if !$1.isEmpty, !$0.contains($1) { $0.append($1) } }
                .map { ChatRoutingMenuItem(label: $0, pick: .model($0)) }))
        return sections
    }
}
