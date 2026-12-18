package credential

import (
	"errors"
	"fmt"
	"strings"
)

// ErrNotFound is the shared missing-credential sentinel used across repository
// and usecase contracts.
var ErrNotFound = errors.New("credential not found")

type Kind string

const (
	KindAPIKey            Kind = "api_key"
	KindOAuthAccessToken  Kind = "oauth_access_token"
	KindOAuthRefreshToken Kind = "oauth_refresh_token"
	KindOAuthTokenSet     Kind = "oauth_token_set"
)

type Ref struct {
	ProviderID string
	Kind       Kind
}

func (r Ref) Validate() error {
	if strings.TrimSpace(r.ProviderID) == "" {
		return fmt.Errorf("credential provider ID must not be empty")
	}
	if strings.TrimSpace(string(r.Kind)) == "" {
		return fmt.Errorf("credential kind must not be empty")
	}
	return nil
}

// Envelope is a sealed credential as persisted: the key version that produced
// the ciphertext plus the AEAD nonce and ciphertext. It carries no plaintext and
// is never rendered by the admin surface.
type Envelope struct {
	KeyVersion string
	Nonce      []byte
	Ciphertext []byte
}
