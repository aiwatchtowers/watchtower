import Foundation
import Testing
import Yams
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Plan Task 10 Step 2a: the reserve pair follows the effective
/// `ai.fallback.peers` list, as `ai models --json`'s `reserve_peer` carries
/// it. A reserve the file names that no longer pairs (outside the list, or no
/// `reserve_peer` at all) is stale: Go reads the fallback as off
/// (`FallbackOn`), it blocks no unrelated save, and Settings offers to clear
/// it.
@MainActor
@Suite("ConfigService stale reserve")
struct ConfigServiceStaleReserveTests {
    init() { ProviderCatalogFixture.seedShared() }

    private func makeTempConfig(_ yaml: String) -> String {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("watchtower-stale-reserve-tests-\(UUID().uuidString)")
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        TestTempDirectories.register(dir.path)
        let path = dir.appendingPathComponent("config.yaml").path
        try? yaml.write(toFile: path, atomically: true, encoding: .utf8)
        return path
    }

    /// The catalog Go writes when the custom peers list leaves the pair out:
    /// no row carries a `reserve_peer`.
    private func catalogOutsideThePeers() -> AIModelCatalog {
        AIModelCatalog(providers: ProviderCatalogFixture.providers().map { row in
            var row = row
            if let caps = row.capabilities {
                row.capabilities = ProviderCapabilities(
                    tools: caps.tools, images: caps.images, pdfs: caps.pdfs, readFolder: caps.readFolder)
            }
            return row
        })
    }

    private func fallback(_ path: String) throws -> [String: Any]? {
        let yaml = try #require(try Yams.load(yaml: String(contentsOfFile: path, encoding: .utf8)) as? [String: Any])
        return (yaml["ai"] as? [String: Any])?["fallback"] as? [String: Any]
    }

    @Test("A stale reserve does not block an unrelated save, and stays as it was")
    func staleReserveDoesNotBlockOtherSaves() throws {
        let path = makeTempConfig("ai: {provider: claude, fallback: {enabled: true, provider: codex}}\nsync: {workers: 2}\n")
        let svc = ConfigService(configPath: path, catalog: catalogOutsideThePeers())
        svc.syncWorkers = 4

        try svc.save()

        #expect(ConfigService(configPath: path).syncWorkers == 4)
        let fb = try fallback(path)
        #expect(fb?["enabled"] as? Bool == true, "only the owner clears it")
        #expect(fb?["provider"] as? String == "codex")
    }

    @Test("A reserve outside the peers list is stale; a paired one is not")
    func staleReserveIsReported() {
        let config = "ai: {provider: claude, fallback: {enabled: true, provider: codex}}\n"
        #expect(ConfigService(configPath: makeTempConfig(config), catalog: catalogOutsideThePeers()).staleReserve == "codex")
        #expect(ConfigService(configPath: makeTempConfig(config)).staleReserve == nil, "the fixture pairs claude and codex")
        #expect(ConfigService(configPath: makeTempConfig("ai: {provider: claude}\n"), catalog: catalogOutsideThePeers())
            .staleReserve == nil, "no reserve set")
        #expect(ConfigService(configPath: makeTempConfig(config), catalog: AIModelCatalog()).staleReserve == nil,
                "unknown before the catalog is read")
    }

    @Test("A reserve the preferred provider does not pair with is stale even when it pairs with another")
    func reserveOfAnotherPairIsStale() {
        let svc = ConfigService(
            configPath: makeTempConfig("ai: {provider: claude, fallback: {enabled: false, provider: claude}}\n"))
        #expect(svc.staleReserve == "claude")
    }

    @Test("Clearing a stale reserve turns the fallback off and saves")
    func clearingAStaleReserve() throws {
        let path = makeTempConfig("ai: {provider: claude, fallback: {enabled: true, provider: codex}}\n")
        let svc = ConfigService(configPath: path, catalog: catalogOutsideThePeers())

        svc.clearReserve()
        #expect(svc.staleReserve == nil)
        #expect(svc.hasUnsavedEdits)
        try svc.save()

        let fb = try fallback(path)
        #expect(fb?["enabled"] as? Bool == false)
        #expect((fb?["provider"] as? String ?? "").isEmpty)
    }

    @Test("An unrelated save keeps the pair another writer set after the load")
    func unrelatedSaveKeepsTheDiskPair() throws {
        let path = makeTempConfig("ai: {provider: claude, fallback: {enabled: true, provider: codex}}\nsync: {workers: 2}\n")
        let svc = ConfigService(configPath: path)
        // The CLI (`watchtower config set`) swaps the pair behind this instance.
        try "ai: {provider: codex, fallback: {enabled: true, provider: claude}}\nsync: {workers: 2}\n"
            .write(toFile: path, atomically: true, encoding: .utf8)
        svc.syncWorkers = 4

        try svc.save()

        let yaml = try #require(try Yams.load(yaml: String(contentsOfFile: path, encoding: .utf8)) as? [String: Any])
        let ai = yaml["ai"] as? [String: Any]
        #expect(ai?["provider"] as? String == "codex", "the cached preferred provider is not written back")
        let fb = try fallback(path)
        #expect(fb?["provider"] as? String == "claude")
        #expect(fb?["enabled"] as? Bool == true)
        #expect(svc.aiProvider == "codex", "the instance adopts the pair it saved over")
        #expect(ConfigService(configPath: path).syncWorkers == 4)
    }

    @Test("An invalid pair on disk is left as it is by an unrelated save, never turned into another pair")
    func invalidDiskPairIsLeftAlone() throws {
        let path = makeTempConfig("ai: {provider: claude}\n")
        let svc = ConfigService(configPath: path)
        try "ai: {provider: codex, fallback: {enabled: true, provider: codex}}\n"
            .write(toFile: path, atomically: true, encoding: .utf8)
        svc.syncWorkers = 3

        try svc.save()

        let ai = try #require(try Yams.load(yaml: String(contentsOfFile: path, encoding: .utf8)) as? [String: Any])["ai"]
            as? [String: Any]
        #expect(ai?["provider"] as? String == "codex")
        let fb = try fallback(path)
        #expect(fb?["provider"] as? String == "codex")
        #expect(fb?["enabled"] as? Bool == true)
    }

    @Test("Editing only the reserve checks it against the preferred provider on disk")
    func reserveEditIsCheckedAgainstTheDiskProvider() throws {
        let path = makeTempConfig("ai: {provider: claude}\n")
        let svc = ConfigService(configPath: path)
        try "ai: {provider: codex}\n".write(toFile: path, atomically: true, encoding: .utf8)
        // Claude is the reserve of the provider on disk (codex), not of the cached one.
        svc.aiFallbackProvider = "claude"
        svc.aiFallbackEnabled = true

        try svc.save()

        let ai = try #require(try Yams.load(yaml: String(contentsOfFile: path, encoding: .utf8)) as? [String: Any])["ai"]
            as? [String: Any]
        #expect(ai?["provider"] as? String == "codex")
        let fb = try fallback(path)
        #expect(fb?["provider"] as? String == "claude")
        #expect(fb?["enabled"] as? Bool == true)
    }

    private func aiSection(_ path: String) throws -> [String: Any]? {
        try #require(try Yams.load(yaml: String(contentsOfFile: path, encoding: .utf8)) as? [String: Any])["ai"]
            as? [String: Any]
    }

    private func models(_ ai: [String: Any]?, _ provider: String) -> [String: Any]? {
        ((ai?["providers"] as? [String: Any])?[provider] as? [String: Any])?["models"] as? [String: Any]
    }

    @Test("A tier edit lands in the bucket of the provider the form showed, not the one another writer switched to")
    func tierEditLandsInTheShownProvidersBucket() throws {
        let path = makeTempConfig(
            "ai: {provider: claude, providers: {claude: {models: {strong: opus}}, codex: {models: {strong: gpt-x}}}}\n")
        let svc = ConfigService(configPath: path)
        try "ai: {provider: codex, providers: {claude: {models: {strong: opus}}, codex: {models: {strong: gpt-x}}}}\n"
            .write(toFile: path, atomically: true, encoding: .utf8)
        svc.aiModelStrong = "sonnet"

        try svc.save()

        let ai = try aiSection(path)
        #expect(ai?["provider"] as? String == "codex")
        #expect(models(ai, "codex")?["strong"] as? String == "gpt-x", "the codex bucket is untouched")
        #expect(models(ai, "claude")?["strong"] as? String == "sonnet")
    }

    @Test("A tier edit for a provider whose models were flat goes to its bucket once another writer switched away")
    func flatTierEditAfterASwitchGoesToTheShownBucket() throws {
        let path = makeTempConfig("ai: {provider: claude, models: {strong: opus}}\n")
        let svc = ConfigService(configPath: path)
        try "ai: {provider: codex, models: {strong: gpt-x}}\n".write(toFile: path, atomically: true, encoding: .utf8)
        svc.aiModelStrong = "sonnet"

        try svc.save()

        let ai = try aiSection(path)
        #expect(ai?["provider"] as? String == "codex")
        #expect((ai?["models"] as? [String: Any])?["strong"] as? String == "gpt-x", "codex's flat models are untouched")
        #expect(models(ai, "claude")?["strong"] as? String == "sonnet")
        #expect(svc.aiProvider == "codex")
        #expect(svc.aiModelStrong == "gpt-x", "after the save the form shows Codex's flat tier, not Claude's edit")
        #expect(!svc.hasUnsavedEdits)
    }

    @Test("An empty ai.provider is the default provider: a tier edit never writes an ai.providers.\"\" bucket")
    func emptyProviderIsTheDefault() throws {
        let path = makeTempConfig("ai: {provider: '', providers: {claude: {models: {strong: opus}}}}\n")
        let svc = ConfigService(configPath: path)
        #expect(svc.aiModelStrong == "opus", "the form shows the default provider's bucket")
        svc.aiModelStrong = "sonnet"

        try svc.save()

        let ai = try aiSection(path)
        let providers = ai?["providers"] as? [String: Any]
        #expect(providers?[""] == nil)
        #expect(models(ai, "claude")?["strong"] as? String == "sonnet")
    }

    @Test("An empty ai.provider is no switch: an unrelated save leaves the default provider's bucket and the provider as on disk")
    func emptyProviderUnrelatedSaveWritesNoBucket() throws {
        let path = makeTempConfig("ai: {provider: '', providers: {claude: {models: {light: 123}}}}\nsync: {workers: 2}\n")
        let svc = ConfigService(configPath: path)
        svc.syncWorkers = 4

        try svc.save()

        let ai = try aiSection(path)
        #expect((ai?["provider"] as? String)?.isEmpty == true)
        let bucket = models(ai, "claude")
        #expect(bucket?["light"] as? Int == 123, "a numeric model id stays as written")
        #expect(bucket?["strong"] == nil, "no missing tier is filled in")
        #expect(bucket?.count == 1)
        #expect((ai?["providers"] as? [String: Any])?.count == 1)
    }

    @Test("With an empty ai.provider the form shows the default provider, and a round trip back to it writes no provider")
    func emptyProviderFormShowsTheDefault() throws {
        let path = makeTempConfig("ai: {provider: '', providers: {claude: {models: {strong: opus}}}}\nsync: {workers: 2}\n")
        let svc = ConfigService(configPath: path)
        #expect(svc.effectiveAIProvider == "claude")
        let preferred = ProviderSettings(config: svc, catalog: AIModelCatalog(), policy: .none).preferred
        #expect(preferred == "claude", "the picker shows the default provider, never a blank row")
        let choices = ProviderSettingsCopy.preferredChoices(
            catalogIDs: ["claude", "codex"], preferred: preferred) { _ in true }
        #expect(!choices.contains(""))

        svc.selectPreferredProvider("codex")
        #expect(svc.effectiveAIProvider == "codex")
        svc.selectPreferredProvider("claude")
        #expect(svc.effectiveAIProvider == "claude")
        #expect(svc.aiModelStrong == "opus")
        #expect(svc.aiModelLight == nil, "the loaded raw value: nil stays nil")
        #expect(svc.aiModel == nil)
        #expect(!svc.hasUnsavedEdits, "a round trip back to the loaded provider is no edit")
        svc.syncWorkers = 4

        try svc.save()

        let ai = try aiSection(path)
        #expect((ai?["provider"] as? String)?.isEmpty == true, "ai.provider is not rewritten to claude")
        #expect(models(ai, "claude")?["strong"] as? String == "opus")
        #expect(models(ai, "claude")?["light"] == nil)
        #expect(models(ai, "codex") == nil)
    }

    @Test("With an empty ai.provider, a round trip after a tier edit restores the raw provider and keeps the edit")
    func emptyProviderRoundTripAfterATierEditKeepsTheRawProvider() throws {
        let path = makeTempConfig("ai: {provider: '', providers: {claude: {models: {strong: opus}}}}\n")
        let svc = ConfigService(configPath: path)
        svc.aiModelStrong = "sonnet"

        svc.selectPreferredProvider("codex")
        svc.selectPreferredProvider("claude")

        #expect(svc.aiProvider?.isEmpty == true, "the loaded raw value, not claude")
        #expect(svc.aiModelStrong == "sonnet", "the tier edit survives the round trip")
        try svc.save()

        let ai = try aiSection(path)
        #expect((ai?["provider"] as? String)?.isEmpty == true, "ai.provider is not rewritten to claude")
        #expect(models(ai, "claude")?["strong"] as? String == "sonnet")
    }

    @Test("An explicit ai.provider round trip restores the loaded raw model fields: no edit waits")
    func explicitProviderRoundTripIsNoEdit() throws {
        let path = makeTempConfig("ai: {provider: claude, model: opus, models: {strong: sonnet}}\n")
        let svc = ConfigService(configPath: path)
        #expect(!svc.hasUnsavedEdits)

        svc.selectPreferredProvider("codex")
        #expect(svc.hasUnsavedEdits)
        svc.selectPreferredProvider("claude")

        #expect(svc.aiModel == "opus")
        #expect(svc.aiModelLight == nil)
        #expect(svc.aiModelStrong == "sonnet")
        #expect(!svc.hasUnsavedEdits)
    }

    @Test("With an empty ai.provider, picking another provider writes it")
    func emptyProviderPickingAnotherWritesIt() throws {
        let path = makeTempConfig("ai: {provider: ''}\n")
        let svc = ConfigService(configPath: path)
        svc.selectPreferredProvider("codex")

        try svc.save()

        #expect(try aiSection(path)?["provider"] as? String == "codex")
    }

    @Test("An unrelated save writes no model field, flat or bucketed")
    func unrelatedSaveWritesNoModels() throws {
        let path = makeTempConfig("ai: {provider: claude, model: opus, models: {light: haiku}}\nsync: {workers: 2}\n")
        let svc = ConfigService(configPath: path)
        try "ai: {provider: claude, model: sonnet, models: {light: fresh-light}}\nsync: {workers: 2}\n"
            .write(toFile: path, atomically: true, encoding: .utf8)
        svc.syncWorkers = 4

        try svc.save()

        let ai = try aiSection(path)
        #expect(ai?["model"] as? String == "sonnet")
        #expect((ai?["models"] as? [String: Any])?["light"] as? String == "fresh-light")
        #expect(ai?["providers"] == nil)
    }

    @Test("A flat tier edit stays flat while its provider is the one on disk")
    func flatTierEditStaysFlat() throws {
        let path = makeTempConfig("ai: {provider: claude, models: {light: haiku}}\n")
        let svc = ConfigService(configPath: path)
        svc.aiModelStrong = "opus"

        try svc.save()

        let ai = try aiSection(path)
        #expect((ai?["models"] as? [String: Any])?["strong"] as? String == "opus")
        #expect((ai?["models"] as? [String: Any])?["light"] as? String == "haiku")
        #expect(ai?["providers"] == nil)
    }

    @Test("Turning a stale reserve on again is still refused")
    func editingToAStaleReserveIsRefused() {
        let path = makeTempConfig("ai: {provider: claude}\n")
        let svc = ConfigService(configPath: path, catalog: catalogOutsideThePeers())
        svc.aiFallbackProvider = "codex"
        svc.aiFallbackEnabled = true
        #expect(throws: (any Error).self) { try svc.save() }
    }
}
