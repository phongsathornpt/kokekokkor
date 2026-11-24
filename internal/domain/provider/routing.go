package provider

import "errors"

// Routing sentinels for the flat route table.
var (
	ErrNoRoute           = errors.New("no upstream route configured")
	ErrInvalidProviderID = errors.New("provider ID must not be empty")
	ErrDuplicateProvider = errors.New("duplicate provider ID")
	ErrUnknownProvider   = errors.New("route references unknown provider")
	ErrInvalidRoute      = errors.New("invalid model route")
	ErrInvalidProtocol   = errors.New("invalid provider protocol")
)

// Request is the routing lookup key: client protocol + operation + model.
type Request struct {
	Protocol  Protocol
	Operation string
	Model     string
}

// RouteTarget is one configured upstream for a model route.
type RouteTarget struct {
	ProviderID string
	Model      string
}

// Attempt is one ordered upstream candidate in a resolved plan.
type Attempt struct {
	Target Target
	Model  string
}

// Plan is the ordered fallback chain for one client request.
type Plan struct {
	RequestedModel string
	Attempts       []Attempt
}

// RetryableStatus reports whether an upstream HTTP status permits pre-commit
// route fallback. This is the single policy shared by the handler transport
// and the gateway use case: 429 and the transient gateway/server errors,
// including the non-standard 529 (provider overloaded) status.
func RetryableStatus(status int) bool {
	switch status {
	case 429, 500, 502, 503, 504, 529:
		return true
	default:
		return false
	}
}
