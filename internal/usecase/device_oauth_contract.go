package usecase

import (
	"context"
	"errors"

	domainoauth "github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
)

var (
	ErrDeviceFlowNotFound     = errors.New("OAuth device flow not found")
	ErrDeviceFlowExpired      = errors.New("OAuth device flow expired")
	ErrOAuthProviderNotDevice = errors.New("OAuth provider does not support device login")
)

// DeviceFlowRepository stores bounded, short-lived pending device logins.
type DeviceFlowRepository interface {
	Put(context.Context, domainoauth.PendingDeviceAuthorization) error
	Get(context.Context, string, string) (domainoauth.PendingDeviceAuthorization, error)
	Update(context.Context, domainoauth.PendingDeviceAuthorization) error
	Delete(context.Context, string, string) error
	DeleteProvider(context.Context, string) error
}

// DeviceClient is the upstream device-authorization wire boundary.
type DeviceClient interface {
	RequestDeviceCode(context.Context, domainoauth.Provider) (domainoauth.DeviceCode, error)
	PollDeviceToken(context.Context, domainoauth.Provider, string) (domainoauth.DeviceTokenResult, error)
}
