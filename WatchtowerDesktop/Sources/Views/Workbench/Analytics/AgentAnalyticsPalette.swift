import SwiftUI

/// The baseline parts' colours, fixed by the part's key (not its rank), so a
/// part keeps its colour from one period to the next. System colours, so
/// each adapts to light and dark.
enum AgentAnalyticsPalette {
    static func color(forPart key: String) -> Color {
        switch key {
        case "tools": .blue
        case "instructions": .purple
        case "skills": .cyan
        case "system": .green
        case "hooks": .orange
        case "deferred_tools": .mint
        case "agents": .indigo
        case "mcp": .teal
        default: .gray
        }
    }

    /// The "N more" remainder.
    static let rest: Color = .gray

    /// The spend categories' colours (`spend.categories` keys) and
    /// Watchtower's own, standing for the mockup's blue, orange, aqua,
    /// yellow and magenta; "Not measured" is grey.
    static func color(forCategory key: String) -> Color {
        switch key {
        case "work": .blue
        case "instructions": .orange
        case "tooling": .teal
        case "output": .yellow
        case "watchtower": .pink
        default: .gray
        }
    }

    /// A cache-write column: new content is the write a growing context
    /// needs anyway, so it is grey; every other reason is a re-write.
    static func color(forCacheReason reason: String) -> Color {
        reason == "new_content" ? rest : .blue
    }
}
