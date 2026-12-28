package api

// How loaded the Mac is (internal/macload/commands.go): the numbers now and
// a chart. Times are RFC 3339 in UTC, whole seconds. A number that could not
// be read is absent, never 0.

// MacLoadGetRequest reads the load now (mac_load.get).
type MacLoadGetRequest struct{}

// MacLoadState is the load now. Only Enabled is there while the owner's
// switch is off, and, as true, when no number could be read this time.
type MacLoadState struct {
	Enabled bool   `json:"enabled"`
	At      string `json:"at,omitempty"`
	// CPUPercent is the busy share of all cores, 0…100.
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
	// MemUsed, MemTotal and SwapUsed are bytes.
	MemUsed  *int64 `json:"mem_used,omitempty"`
	MemTotal *int64 `json:"mem_total,omitempty"`
	SwapUsed *int64 `json:"swap_used,omitempty"`
	// MemPressure is the system's own level: "normal", "warning" or
	// "critical".
	MemPressure string `json:"mem_pressure,omitempty"`
	// DiskFree and DiskTotal are bytes of the data volume.
	DiskFree  *int64 `json:"disk_free,omitempty"`
	DiskTotal *int64 `json:"disk_total,omitempty"`
}

// MacLoadHistoryRequest reads one chart (mac_load.history). Period is
// "hour", "day", "week" or "year".
type MacLoadHistoryRequest struct {
	Period string `json:"period"`
}

// MacLoadHistory is the load over the period that ends now. While the
// owner's switch is off only Enabled is there.
type MacLoadHistory struct {
	Enabled     bool   `json:"enabled"`
	Start       string `json:"start,omitempty"`
	End         string `json:"end,omitempty"`
	StepSeconds int    `json:"step_seconds,omitempty"`
	// Points are oldest first, at most 180. A step without samples has no
	// point: a gap in the chart.
	Points []MacLoadPoint `json:"points,omitzero"`
}

// MacLoadPoint is the average over one step of the chart.
type MacLoadPoint struct {
	// At is the beginning of the step.
	At         string   `json:"at"`
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
	// CPUPeak is the busiest minute's CPU; only a year has it.
	CPUPeak         *float64 `json:"cpu_peak,omitempty"`
	MemUsed         *int64   `json:"mem_used,omitempty"`
	SwapUsed        *int64   `json:"swap_used,omitempty"`
	DiskUsedPercent *float64 `json:"disk_used_percent,omitempty"`
	// ReadPerSecond and WrittenPerSecond are bytes, all drives together.
	ReadPerSecond    *int64 `json:"read_per_second,omitempty"`
	WrittenPerSecond *int64 `json:"written_per_second,omitempty"`
}
