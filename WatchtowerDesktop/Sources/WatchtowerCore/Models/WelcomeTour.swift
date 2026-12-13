import Foundation

// The welcome tour's data (`Sources/WelcomeTourWeb/data/`): the map's module
// catalog, its IN/OUT table, the stories it plays, the "Where it runs"
// article and the claims table its tests hold the copy to. The bundled page
// reads the same files; these types exist for the app's routes and the tests.

/// One key of a module's WHAT IT CAN DO console.
package struct WelcomeTourFeature: Codable, Equatable, Sendable {
    package let name: String
    package let line: String
}

/// A module of the map. `opens` is where **Open <module>** goes: a
/// `SidebarDestination` raw value or an Inbox nav host (`InboxRoute.fromNavHost`);
/// nil for a module with no screen of its own (no Open button).
package struct WelcomeTourModule: Codable, Equatable, Sendable {
    package let id: String
    package let name: String
    package let hook: String
    package let what: String
    package let example: String
    package let underTheHood: String
    package let needs: String
    package let features: [WelcomeTourFeature]
    /// The module's user-guide page, a repo path under `docs/guide/`.
    package let guide: String
    package let opens: String?

    private enum CodingKeys: String, CodingKey {
        case id, name, hook, what, example, needs, features, guide, opens
        case underTheHood = "under_the_hood"
    }
}

private struct WelcomeTourCatalog: Codable {
    let modules: [WelcomeTourModule]
}

/// A row of a module's IN or OUT list: a module id or a source chip, and
/// what flows along it. Stored as a `[id, label]` pair.
package struct WelcomeTourIORow: Codable, Equatable, Sendable {
    package let id: String
    package let label: String

    package init(from decoder: Decoder) throws {
        var pair = try decoder.unkeyedContainer()
        id = try pair.decode(String.self)
        label = try pair.decode(String.self)
    }

    package func encode(to encoder: Encoder) throws {
        var pair = encoder.unkeyedContainer()
        try pair.encode(id)
        try pair.encode(label)
    }
}

/// What flows into a module and what it gives back.
package struct WelcomeTourIO: Codable, Equatable, Sendable {
    package let inputs: [WelcomeTourIORow]
    package let outputs: [WelcomeTourIORow]

    private enum CodingKeys: String, CodingKey {
        case inputs = "in"
        case outputs = "out"
    }
}

/// A story of *See it work together*, played step by step on the map.
package struct WelcomeTourStory: Codable, Equatable, Sendable {
    package struct Saved: Codable, Equatable, Sendable {
        package let label: String
        package let value: String
    }

    package struct Step: Codable, Equatable, Sendable {
        package enum Device: String, Codable, Sendable {
            case mac, iphone
        }

        /// The module (or the core) the ball flies to.
        package let at: String
        package let dev: Device
        /// Outside tools the step pulls from.
        package let src: [String]
        /// Outside tools the step sends to.
        package let out: [String]
        /// Minutes saved, added to the map's counter.
        package let save: Int
        package let text: String
    }

    package let id: String
    package let title: String
    package let payoff: String
    /// The scoreboard: three lines of what you saved.
    package let saved: [Saved]
    package let steps: [Step]
}

/// The *Where it runs* article: five chapters, the console's callouts and
/// the security list.
package struct WelcomeTourWhere: Codable, Equatable, Sendable {
    package struct Chapter: Codable, Equatable, Sendable {
        package let tag: String
        package let title: String
        /// HTML paragraphs (`<b>` only), as the page renders them.
        package let paragraphs: [String]
        /// The iCloud and Relay channels side by side.
        package let comparison: [Channel]?
        /// Paragraphs after the comparison.
        package let after: [String]?
        package let availability: [AvailabilityRow]?
        /// The chapter ends with the security list.
        package let security: Bool
    }

    package struct Channel: Codable, Equatable, Sendable {
        package let name: String
        package let color: String
        package let sub: String
        package let points: [String]
    }

    package struct AvailabilityRow: Codable, Equatable, Sendable {
        package enum Status: String, Codable, Sendable {
            case available
            case planned
            case availablePaid = "available-paid"
            case availableFree = "available-free"
        }

        package let name: String
        package let status: Status
        /// The claim this row's badge reports on; the badge must agree
        /// with the claim's status.
        package let claim: String?
    }

    package struct SecurityItem: Codable, Equatable, Sendable {
        package let title: String
        package let line: String
    }

    /// The small console callout beside a clicked element.
    package struct Callout: Codable, Equatable, Sendable {
        package let title: String
        package let color: String
        package let facts: [String]
    }

    package let chapters: [Chapter]
    package let security: [SecurityItem]
    package let callouts: [String: Callout]
}

/// A privacy or security claim the tour makes. An available claim rests on
/// `phrase` in the repo file `source`; a planned one must say so.
package struct WelcomeTourClaim: Codable, Equatable, Sendable {
    package enum Status: String, Codable, Sendable {
        case available, planned
    }

    package let id: String
    package let status: Status
    package let source: String?
    package let phrase: String?
    /// A regular expression: a string it matches states this claim.
    package let trigger: String
}

/// The claims table and the tags of the strings that state a claim.
package struct WelcomeTourClaims: Codable, Equatable, Sendable {
    package let claims: [WelcomeTourClaim]
    /// JSON path of a tour string (`where.chapters[0].paragraphs[1]`) → claim id.
    package let tags: [String: String]
}

/// Every data file of the tour, decoded.
package struct WelcomeTourBundle: Sendable {
    package let modules: [WelcomeTourModule]
    package let io: [String: WelcomeTourIO]
    package let stories: [WelcomeTourStory]
    package let whereItRuns: WelcomeTourWhere
    package let claims: WelcomeTourClaims
    private let strings: [WelcomeTourString]

    fileprivate init(
        modules: [WelcomeTourModule],
        io: [String: WelcomeTourIO],
        stories: [WelcomeTourStory],
        whereItRuns: WelcomeTourWhere,
        claims: WelcomeTourClaims,
        strings: [WelcomeTourString]
    ) {
        self.modules = modules
        self.io = io
        self.stories = stories
        self.whereItRuns = whereItRuns
        self.claims = claims
        self.strings = strings
    }

    /// Every string of the copy files (catalog, IN/OUT table, stories, where),
    /// with its JSON path: the file name without `.json`, then keys and
    /// indexes, e.g. `catalog.modules[19].under_the_hood`. The claims file
    /// itself is not copy and is left out, as is a `claim` field (an id).
    package func allStrings() -> [(path: String, text: String)] {
        strings.map { ($0.path, $0.text) }
    }
}

private struct WelcomeTourString: Sendable {
    let path: String
    let text: String
}

package enum WelcomeTourData {
    package enum LoadError: Error, Equatable {
        case unreadable(file: String, reason: String)
    }

    /// Reads the tour's data files from `folder`; throws on a missing or
    /// undecodable file, naming it.
    package static func load(from folder: URL) throws -> WelcomeTourBundle {
        let catalog: WelcomeTourCatalog = try decode("catalog", in: folder)
        return try WelcomeTourBundle(
            modules: catalog.modules,
            io: decode("module-io", in: folder),
            stories: decode("stories", in: folder),
            whereItRuns: decode("where", in: folder),
            claims: decode("claims", in: folder),
            strings: ["catalog", "module-io", "stories", "where"].flatMap { try strings(of: $0, in: folder) }
        )
    }

    private static func data(_ name: String, in folder: URL) throws -> Data {
        do {
            return try Data(contentsOf: folder.appendingPathComponent(name + ".json"))
        } catch {
            throw LoadError.unreadable(file: name + ".json", reason: error.localizedDescription)
        }
    }

    private static func decode<T: Decodable>(_ name: String, in folder: URL) throws -> T {
        do {
            return try JSONDecoder().decode(T.self, from: data(name, in: folder))
        } catch let error as LoadError {
            throw error
        } catch {
            throw LoadError.unreadable(file: name + ".json", reason: String(describing: error))
        }
    }

    private static func strings(of name: String, in folder: URL) throws -> [WelcomeTourString] {
        let object: Any
        do {
            object = try JSONSerialization.jsonObject(with: data(name, in: folder))
        } catch let error as LoadError {
            throw error
        } catch {
            throw LoadError.unreadable(file: name + ".json", reason: error.localizedDescription)
        }
        var out: [WelcomeTourString] = []
        collect(object, path: name, into: &out)
        return out
    }

    private static func collect(_ value: Any, path: String, into out: inout [WelcomeTourString]) {
        switch value {
        case let text as String:
            out.append(WelcomeTourString(path: path, text: text))
        case let array as [Any]:
            for (index, element) in array.enumerated() {
                collect(element, path: "\(path)[\(index)]", into: &out)
            }
        case let object as [String: Any]:
            for key in object.keys.sorted() where key != "claim" {
                if let element = object[key] { collect(element, path: "\(path).\(key)", into: &out) }
            }
        default:
            break // numbers and booleans carry no copy
        }
    }
}
