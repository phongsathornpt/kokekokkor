package model

// MITMAliasView is one IDE-model to target-route mapping.
type MITMAliasView struct {
	Alias  string
	Target string
}

// MITMToolView is one supported intercept target.
type MITMToolView struct {
	ID            string
	Name          string
	Description   string
	Hosts         []string
	DefaultModels []string
	Aliases       []MITMAliasView
	DNSActive     bool
	AliasSpec     string
}

// MITMData is the MITM feature contract.
type MITMData struct {
	CSRF        string
	Configured  bool
	Running     bool
	CertExists  bool
	CertTrusted bool
	IsAdmin     bool
	ListenAddr  string
	Tools       []MITMToolView
	Routes      []RouteOption
}
