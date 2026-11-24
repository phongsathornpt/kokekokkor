package usecase

import (
	"context"
)

// Credentials is the application boundary for gateway credential rotation.
type Credentials interface {
	HasAPIKey(string) bool
	Editable() bool
	ForgetProvider(string)
	SetAPIKey(context.Context, string, string) error
	DeleteAPIKey(context.Context, string) error
}
