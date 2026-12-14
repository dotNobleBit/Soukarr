package providers

import "errors"

// These errors let callers classify provider failures without logging raw
// responses, transport URLs, or credentials.
var (
	ErrAuthentication = errors.New("authentication failed")
	ErrPermissions    = errors.New("insufficient permissions")
	ErrRateLimited    = errors.New("rate limited")
	ErrNetwork        = errors.New("network failure")
)
