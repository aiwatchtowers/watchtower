import SwiftUI

/// **Record** for the next meeting: the one control that starts a meeting's capture from the Inbox's meeting row and
/// the Apps card (ask #1949). Disabled while another capture runs (`AppEnvironment.canStartCapture`).
struct MeetingRecordButton: View {
    @Environment(AppEnvironment.self) private var env
    let card: NextMeetingCardModel

    var body: some View {
        RecordButton {
            Task { await env.recorder.recordMeeting(card.meetingEvent) }
        }
        .disabled(!env.canStartCapture)
    }
}
