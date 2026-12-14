package agentbrowser

// StorageState is Playwright's storageState JSON: the cookies and the
// origins' localStorage a browser context starts with.
type StorageState struct {
	Cookies []Cookie `json:"cookies"`
	Origins []Origin `json:"origins"`
}

// Cookie is one cookie of a StorageState. Expires is Unix seconds, -1 for a
// session cookie; SameSite is "Strict", "Lax" or "None".
type Cookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires"`
	HTTPOnly bool    `json:"httpOnly"`
	Secure   bool    `json:"secure"`
	SameSite string  `json:"sameSite"`
}

// Origin is one origin's localStorage in a StorageState.
type Origin struct {
	Origin       string             `json:"origin"`
	LocalStorage []LocalStorageItem `json:"localStorage"`
}

// LocalStorageItem is one localStorage entry of an Origin.
type LocalStorageItem struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
