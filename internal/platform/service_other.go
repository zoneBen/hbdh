//go:build !windows

package platform

import (
	"context"
	"errors"
)

// IsWindowsService always reports false outside Windows.
func IsWindowsService() bool { return false }

// RunWindowsService is unavailable outside Windows.
func RunWindowsService(string, func(context.Context) error) error {
	return errors.New("windows service mode is only available on windows")
}
