import Foundation
import Testing
@testable import WatchtowerDesktop

@Suite("TranscriptionConfig.fromDefaults")
struct TranscriptionSettingsTests {
    /// Isolated UserDefaults suite so tests never touch `.standard`.
    private func makeSuite() throws -> UserDefaults {
        let name = "transcription-tests-\(UUID().uuidString)"
        return try #require(UserDefaults(suiteName: name))
    }

    @Test("Empty suite yields struct defaults")
    func emptyDefaults() throws {
        let config = TranscriptionConfig.fromDefaults(try makeSuite())
        #expect(config == TranscriptionConfig())
    }

    @Test("Reads overrides from the suite")
    func readsOverrides() throws {
        let defaults = try makeSuite()
        defaults.set("ru,en", forKey: "transcription.langset")
        defaults.set(15.0, forKey: "transcription.windowSec")
        defaults.set(0.7, forKey: "transcription.langThreshold")
        defaults.set(0.1, forKey: "transcription.margin")

        let config = TranscriptionConfig.fromDefaults(defaults)
        #expect(config.langset == ["ru", "en"])
        #expect(config.windowSec == 15.0)
        #expect(config.langThreshold == 0.7)
        #expect(config.margin == 0.1)
        #expect(config.forcedLanguage == nil)
    }

    @Test("Non-empty force language disables detection")
    func forcedLanguage() throws {
        let defaults = try makeSuite()
        defaults.set("uk", forKey: "transcription.forceLang")
        let config = TranscriptionConfig.fromDefaults(defaults)
        #expect(config.forcedLanguage == "uk")
    }

    @Test("Blank force language stays nil")
    func blankForceLanguageIsNil() throws {
        let defaults = try makeSuite()
        defaults.set("   ", forKey: "transcription.forceLang")
        let config = TranscriptionConfig.fromDefaults(defaults)
        #expect(config.forcedLanguage == nil)
    }

    @Test("Absent speech gate key keeps the gate on")
    func speechGateDefaultsOn() throws {
        #expect(TranscriptionConfig.fromDefaults(try makeSuite()).speechGate)
    }

    @Test("Reads the speech gate kill switch")
    func speechGateKillSwitch() throws {
        let defaults = try makeSuite()
        defaults.set(false, forKey: "transcription.speechGate")
        #expect(!TranscriptionConfig.fromDefaults(defaults).speechGate)
    }

    @Test("Recordings are not private unless the default is turned on")
    func privateByDefault() throws {
        #expect(!TranscriptionConfig.fromDefaults(try makeSuite()).privateByDefault)
        let defaults = try makeSuite()
        defaults.set(true, forKey: TranscriptionConfig.privateByDefaultKey)
        #expect(TranscriptionConfig.fromDefaults(defaults).privateByDefault)
    }

    @Test("Absent diarization threshold keeps the default")
    func diarizationThresholdDefault() throws {
        let config = TranscriptionConfig.fromDefaults(try makeSuite())
        #expect(config.diarizationThreshold == 0.6)
    }

    @Test("Reads the diarization threshold override")
    func diarizationThresholdOverride() throws {
        let defaults = try makeSuite()
        defaults.set(0.55, forKey: "transcription.diarizationThreshold")
        let config = TranscriptionConfig.fromDefaults(defaults)
        #expect(config.diarizationThreshold == 0.55)
    }

    @Test("Out-of-range diarization threshold falls back to the default")
    func diarizationThresholdOutOfRange() throws {
        let defaults = try makeSuite()
        defaults.set(1.5, forKey: "transcription.diarizationThreshold")
        let config = TranscriptionConfig.fromDefaults(defaults)
        #expect(config.diarizationThreshold == 0.6)
    }

    @Test("The struct defaults pin the shipped configuration")
    func structDefaults() throws {
        let config = TranscriptionConfig()
        // 30 s windows: raised from 20 after the 2026-08-07 full-recording A/B
        // (longer context recovers quiet-speaker replies). Conditioning dark.
        #expect(config.windowSec == 30)
        #expect(config.contextPrompt == false)
    }

    @Test("Absent context prompt keeps the dark default")
    func contextPromptDefault() throws {
        let config = TranscriptionConfig.fromDefaults(try makeSuite())
        #expect(config.contextPrompt == false)
    }

    @Test("Reads the context prompt override")
    func contextPromptOverride() throws {
        let defaults = try makeSuite()
        defaults.set(true, forKey: "transcription.contextPrompt")
        let config = TranscriptionConfig.fromDefaults(defaults)
        #expect(config.contextPrompt)
    }

    @Test("Empty langset falls back to default")
    func emptyLangsetFallsBack() throws {
        let defaults = try makeSuite()
        defaults.set("  , ,", forKey: "transcription.langset")
        let config = TranscriptionConfig.fromDefaults(defaults)
        #expect(config.langset == ["ru", "uk", "en"])
    }

    @Test("Preload before meetings keeps its stored value; absent = on")
    func testMeetingPreloadKeepsItsStoredValue() throws {
        let defaults = try makeSuite()
        #expect(MeetingRecorderCenter.preloadsBeforeMeetings(defaults))
        defaults.set(false, forKey: "transcription.preloadBeforeMeetings")
        #expect(!MeetingRecorderCenter.preloadsBeforeMeetings(defaults))
    }

    @Test("Apple engine: the first supported meeting language wins")
    func appleLocaleTakesTheFirstSupportedLanguage() {
        #expect(AppleLocaleCatalog.resolveLocale(langset: ["ru", "uk", "en"]) == Locale(identifier: "ru-RU"))
    }

    @Test("Apple engine: a language with no Apple model is skipped")
    func appleLocaleSkipsAnUnsupportedLanguage() {
        // Apple ships no Ukrainian model: "uk" is skipped, not defaulted.
        #expect(AppleLocaleCatalog.resolveLocale(langset: ["uk", "ru"]) == Locale(identifier: "ru-RU"))
    }

    @Test("Apple engine: nothing supported gives en-US")
    func appleLocaleFallsBackToEnglish() {
        #expect(AppleLocaleCatalog.resolveLocale(langset: ["uk"]) == Locale(identifier: "en-US"))
    }
}
