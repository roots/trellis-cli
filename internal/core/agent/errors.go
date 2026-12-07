package agent

import "fmt"

// Structured core/v1 wire error codes (docs/spec/01-core.md Section 11.2).
const (
	CodeProtocolMismatch = "protocol_mismatch"
	CodeOSMismatch       = "os_mismatch"
	CodeProviderMissing  = "provider_missing"
	CodeModeUnknown      = "mode_unknown"
	CodeLockHeld         = "lock_held"
	CodePlanChanged      = "plan_changed"
	CodeCheckFailed      = "check_failed"
	CodeInvalidRequest   = "invalid_request"
	CodeInternal         = "internal"
)

// WireError is a structured error returned over the core/v1 NDJSON protocol.
type WireError struct {
	Code    string `json:"code"`
	Message string `json:"error"`
	Hint    string `json:"hint,omitempty"`
}

func (e *WireError) Error() string {
	if e.Code == "" {
		return e.Message
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// NewError builds a structured WireError.
func NewError(code, msg, hint string) *WireError {
	return &WireError{Code: code, Message: msg, Hint: hint}
}
