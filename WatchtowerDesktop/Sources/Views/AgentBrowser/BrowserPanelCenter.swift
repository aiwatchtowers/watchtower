import Observation

/// The panels of the app's agent browsers, one for each session or chat, so that a
/// panel is as it was when the owner comes back to the page. No host (another app
/// serves the workspace): no panels.
@MainActor
@Observable
final class BrowserPanelCenter {
    var host: BrowserHost? {
        didSet { if host !== oldValue { models = [:] } }
    }

    @ObservationIgnored private var models: [BrowserKey: BrowserPanelModel] = [:]

    init(host: BrowserHost? = nil) { self.host = host }

    func model(for key: BrowserKey) -> BrowserPanelModel? {
        guard let host else { return nil }
        if let model = models[key] { return model }
        let model = BrowserPanelModel(key: key, host: host)
        models[key] = model
        return model
    }
}
