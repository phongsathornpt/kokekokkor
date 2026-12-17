package model

// ProviderView is the presentation shape shared by overview and providers.
type ProviderView struct {
	ID             string
	Protocol       string
	BaseURL        string
	Enabled        bool
	OAuthAvailable bool
	OAuthConnected bool
	APIKey         bool
}

// ProviderOption feeds provider datalists in feature forms.
type ProviderOption struct {
	ID       string
	Protocol string
}

// ProvidersData is the providers feature contract.
type ProvidersData struct {
	CSRF               string
	Editable           bool
	CredentialEditable bool
	Providers          []ProviderView
}
