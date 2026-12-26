package accounts

// ICSKey is an ICS feed's account key (a hash of the feed URL): what a
// sign-in on another host compares before it stores the feed.
func ICSKey(feedURL string) string { return icsKey(feedURL) }
