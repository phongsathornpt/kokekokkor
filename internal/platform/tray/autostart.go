package tray

import "os"

// IsAutoStartEnabled reports whether kokekokkor is registered to launch on login.
func IsAutoStartEnabled() bool {
	return isAutoStartEnabledPlatform()
}

// EnableAutoStart registers exe (plus args) to launch automatically on OS login.
func EnableAutoStart(exe string, args ...string) error {
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return err
		}
	}
	return enableAutoStartPlatform(exe, args)
}

// DisableAutoStart removes the OS login autostart registration without killing
// the current process if it was started by the login agent.
func DisableAutoStart() error {
	return disableAutoStartPlatform()
}
