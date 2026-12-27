import SwiftUI
import WatchtowerCore

/// List row for a standalone `.recording` entry in the unified Meetings list
/// (ad-hoc recording, or one whose linked event was pruned by sync
/// retention). Visual weight matches `CalendarEventRow`.
struct MeetingRecordingRow: View {
    let item: RecordingListItem
    let isSelected: Bool
    /// What the search found, marked in the title.
    var titleMatches: [Range<String.Index>] = []
    /// The search's first match outside the title: one more line under the row's.
    var place: RecordingPlace?

    var body: some View {
        HStack(alignment: .top, spacing: 8) {
            Image(systemName: "waveform")
                .font(.caption)
                .foregroundStyle(.secondary)
                .frame(width: 16)

            VStack(alignment: .leading, spacing: 3) {
                (titleMatches.isEmpty
                    ? Text(item.title) : Text(RecordingHighlight.text(item.title, matches: titleMatches)))
                    .font(.callout)
                    .lineLimit(2)

                if let subtitle = Self.subtitle(for: item) {
                    Label(subtitle, systemImage: "calendar")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }

                HStack(spacing: 8) {
                    Text(TranscriptFormatting.formattedDate(item.createdAt))
                    Text(TranscriptFormatting.formatDuration(item.durationSec))
                    TranscriptLangBadges(langStatsJSON: item.langStats)
                }
                .font(.caption2)
                .foregroundStyle(.secondary)

                if let place {
                    Text(Self.placeLine(place))
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                }
            }

            Spacer()

            VStack(spacing: 4) {
                if item.isPrivate {
                    PrivateRecordingBadge()
                }
                if item.hasNotes {
                    Image(systemName: "doc.text")
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                        .help("Has meeting notes")
                }
                if item.hasRecap {
                    Image(systemName: "sparkles")
                        .font(.caption2)
                        .foregroundStyle(.purple)
                        .help("Has AI recap")
                }
            }
        }
        .padding(8)
        .background(backgroundStyle, in: RoundedRectangle(cornerRadius: 8))
    }

    private var backgroundStyle: Color {
        isSelected ? Color.accentColor.opacity(0.12) : Color.secondary.opacity(0.04)
    }

    /// The linked-event provenance label to show under the title — non-nil
    /// only when the recording has a linked event whose title actually adds
    /// information (present, non-empty, and distinct from the recording's own
    /// title). Migrated from the deleted `RecordingsListView`'s subtitle.
    static func subtitle(for item: RecordingListItem) -> String? {
        guard let eventTitle = item.eventTitle, !eventTitle.isEmpty, eventTitle != item.title else {
            return nil
        }
        return eventTitle
    }

    /// The excerpt with its match marked, after the name of the field it is
    /// from; what was said in the recording has no name before it.
    static func placeLine(_ place: RecordingPlace) -> AttributedString {
        let source = switch place.source {
        case .event: "Meeting: "
        case .people: "People: "
        case .notes: "Notes: "
        case .transcript: ""
        }
        return AttributedString(source) + RecordingHighlight.text(place.excerpt.text, matches: [place.excerpt.match])
    }
}

/// Marks the matches of the search in recordings in a text.
enum RecordingHighlight {
    struct Piece: Equatable {
        var text: String
        let isMatch: Bool
    }

    static func text(_ text: String, matches: [Range<String.Index>]) -> AttributedString {
        pieces(of: text, matches: matches).reduce(into: AttributedString()) { marked, piece in
            var part = AttributedString(piece.text)
            if piece.isMatch { part.backgroundColor = Color.yellow.opacity(ChipTint.strokeOpacity) }
            marked += part
        }
    }

    /// `text` cut into matched and other parts. A match may end inside a
    /// Character (a word before U+200D): the whole Character is marked.
    static func pieces(of text: String, matches: [Range<String.Index>]) -> [Piece] {
        var pieces: [Piece] = []
        for index in text.indices {
            let next = text.index(after: index)
            let isMatch = matches.contains { $0.lowerBound < next && index < $0.upperBound }
            if pieces.last?.isMatch == isMatch {
                pieces[pieces.count - 1].text.append(text[index])
            } else {
                pieces.append(Piece(text: String(text[index]), isMatch: isMatch))
            }
        }
        return pieces
    }
}
