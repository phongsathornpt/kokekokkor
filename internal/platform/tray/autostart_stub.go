//go:build !darwin && !linux && !windows

package tray

import "errors"

func isAutoStartEnabledPlatform() bool { return false }
func enableAutoStartPlatform(string, []string) error {
	return errors.New("autostart unsupported on this OS")
}
func disableAutoStartPlatform() error { return nil }
