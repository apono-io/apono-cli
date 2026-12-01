//go:build !(cgo && (darwin || linux))

package credentials

import (
	"context"
	"errors"
)

// ErrOnePasswordUnsupported is returned by builds without the 1Password desktop app integration.
// The SDK needs CGO on macOS and Linux; release builds use CGO_ENABLED=0, and OpenBSD is not supported.
var ErrOnePasswordUnsupported = errors.New("this build of the Apono CLI cannot read credentials from 1Password (built without CGO or on an unsupported OS); open the credential in the 1Password app instead")

func resolveFromOnePassword(context.Context, string) (string, error) {
	return "", ErrOnePasswordUnsupported
}
