package model

// Chrome is the shared shell state required by layout/sidebar/topbar.
type Chrome struct {
	ActiveSection   string
	CSRF            string
	ProviderEnabled int
	ProviderTotal   int
	RouteTotal      int
	MITMConfigured  bool
	MITMRunning     bool
}
