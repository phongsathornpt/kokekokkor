package model

// ProviderView is the presentation shape shared by overview and providers.
type ProviderView struct {
	ID             string
	Protocol       string
	BaseURL        string
	Enabled        bool
	OAuthAvailable bool
	OAuthConnected bool
	OAuthDevice    bool
	OAuthEmail     string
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

// EnabledCount reports how many catalogued providers are currently enabled.
func (d ProvidersData) EnabledCount() int {
	count := 0
	for _, p := range d.Providers {
		if p.Enabled {
			count++
		}
	}
	return count
}

// APIKeyCount reports how many providers have a stored API key.
func (d ProvidersData) APIKeyCount() int {
	count := 0
	for _, p := range d.Providers {
		if p.APIKey {
			count++
		}
	}
	return count
}

// OAuthCount reports how many providers have an active OAuth connection.
func (d ProvidersData) OAuthCount() int {
	count := 0
	for _, p := range d.Providers {
		if p.OAuthConnected {
			count++
		}
	}
	return count
}

// HasOAuthProviders reports whether any provider exposes OAuth controls.
func (d ProvidersData) HasOAuthProviders() bool {
	for _, p := range d.Providers {
		if p.OAuthAvailable {
			return true
		}
	}
	return false
}

// DeviceOAuthView is the HTMX partial shown during a device-code login.
type DeviceOAuthView struct {
	ProviderID              string
	CSRF                    string
	FlowID                  string
	UserCode                string
	VerificationURIComplete string
	PollTrigger             string
	Message                 string
	Error                   bool
	ErrorCode               string
}
