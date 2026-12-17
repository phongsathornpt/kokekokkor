package model

// OverviewData is the overview feature contract.
type OverviewData struct {
	ProviderEnabled int
	ProviderTotal   int
	KeyConfigured   int
	OAuthConnected  int
	DefaultSet      int
	DefaultTotal    int
	RouteTotal      int
	MITMConfigured  bool
	MITMRunning     bool
	MITMCertExists  bool
	MITMCertTrusted bool
	Providers       []ProviderView
	Defaults        []DefaultView
}
