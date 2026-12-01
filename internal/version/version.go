package version

import "fmt"

// Build metadata injected at compile time via -ldflags "-X geosort/internal/version...".
var (
	Version   = "0.4.0"
	BuildDate = "dev"
	Commit    = ""
)

// Metadata describes the running build for API and UI display.
type Metadata struct {
	Version   string `json:"version"`
	BuildDate string `json:"buildDate"`
	Commit    string `json:"commit,omitempty"`
	Label     string `json:"label"`
}

// Info returns structured build version metadata.
func Info() Metadata {
	label := "v" + Version
	if Commit != "" {
		label = fmt.Sprintf("v%s (%s)", Version, Commit)
	}
	return Metadata{
		Version:   Version,
		BuildDate: BuildDate,
		Commit:    Commit,
		Label:     label,
	}
}

// String returns a human-readable version banner.
func String() string {
	info := Info()
	if info.BuildDate != "" && info.BuildDate != "dev" {
		return fmt.Sprintf("GeoSort %s (built %s)", info.Label, info.BuildDate)
	}
	return fmt.Sprintf("GeoSort %s", info.Label)
}
