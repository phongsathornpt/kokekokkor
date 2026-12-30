//go:build !darwin && !linux && !windows

package tray

import (
	"context"
	"errors"
)

func platformTraySupported() bool { return false }

func runPlatformTray(_ context.Context, _ Config) error {
	return errors.New("system tray is not supported on this platform")
}
