package company

import (
	"net/url"
	"strings"

	"watchtower/internal/slackapp"
)

// Invitation is the message an owner sends colleagues so they connect the
// company's apps: where to get Watchtower, the connect link, and the code for
// when the link does not open. slackAppLink (SlackAppLink, "" when this Mac
// does not know the company's Slack app) adds one more line. `company share`
// and `company publish` both build it here so they never drift. Plain text,
// "\n" line breaks, no trailing newline.
func Invitation(company, link, code, slackAppLink string) string {
	lines := []string{
		"Connect Watchtower to " + company + ":",
		"1. No Watchtower yet? Download it: " + slackapp.ReleasePage,
		"2. Open Watchtower, then open this link: " + link,
		"3. If the link does not open: in Watchtower, Connections → Connect with a company code, paste:",
		code,
	}
	if slackAppLink != "" {
		lines = append(lines, "Watchtower's app in Slack: "+slackAppLink)
	}
	return strings.Join(lines, "\n")
}

// SlackAppLink is Slack's deep link to the About tab of a team's app; ""
// when either id is unknown.
func SlackAppLink(teamID, appID string) string {
	if teamID == "" || appID == "" {
		return ""
	}
	return "slack://app?team=" + url.QueryEscape(teamID) + "&id=" + url.QueryEscape(appID) + "&tab=about"
}
