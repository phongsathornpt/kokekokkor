package model

// DefaultView is the protocol default row.
type DefaultView struct {
	Protocol   string
	ProviderID string
}

// RouteView is a model route with its failover chain.
type RouteView struct {
	Model      string
	Targets    []string
	TargetSpec string
}

// RouteOption feeds route datalists in feature forms.
type RouteOption struct {
	Model      string
	TargetSpec string
}

// RoutesData is the routes/defaults feature contract.
type RoutesData struct {
	CSRF      string
	Editable  bool
	Defaults  []DefaultView
	Routes    []RouteView
	Providers []ProviderOption
}
