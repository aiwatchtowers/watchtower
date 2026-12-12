package watchman

import "watchtower/internal/db"

// ProjectSettingKeys lists every project setting of Watchman and its values,
// strictest first (#2730). It is db.WatchmanProjectSettingKeys: the writers in
// db validate against it, and db cannot import this package.
var ProjectSettingKeys = db.WatchmanProjectSettingKeys

// ValidProjectSetting refuses a key or a value that is not listed.
func ValidProjectSetting(key, value string) error {
	return db.ValidWatchmanProjectSetting(key, value)
}

// IsLoosening reports whether changing key from → to lets Watchman do more:
// "" is the missing row (the key's default, auto_merge all), an unknown from
// reads as the strictest, an unknown to (or key) is always loosening, so a
// screen never takes it for a safe change.
func IsLoosening(key, from, to string) bool {
	fromRank, ok := db.WatchmanSettingRank(key, from)
	if !ok {
		return true
	}
	if to != "" && ValidProjectSetting(key, to) != nil {
		return true
	}
	toRank, _ := db.WatchmanSettingRank(key, to)
	return toRank > fromRank
}
