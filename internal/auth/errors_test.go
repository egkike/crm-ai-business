package auth

import (
	"errors"
	"fmt"
	"testing"
)

// TestCallerErrorSentinelsAreTyped pins rider R2-sentinel-type (review
// 68febdeb10f15fde): the sentinels are declared *CallerError, not bare error, so
// a consumer reads Code()/Message() directly instead of doing the errors.As
// dance over a value it already knows.
//
// The typing must not cost the matching behavior: the resolver and the use cases
// wrap an outer failure with %w, and errors.Is has to find the sentinel through
// the wrap. That is what this test pins — the declared type AND the wrap.
func TestCallerErrorSentinelsAreTyped(t *testing.T) {
	sentinels := map[*CallerError]CallerErrorCode{
		ErrMissingCallerID: CodeMissingCallerID,
		ErrAccountDisabled: CodeAccountDisabled,
		ErrUnknownCaller:   CodeUnknownCaller,
	}

	for sentinel, wantCode := range sentinels {
		wrapped := fmt.Errorf("resolver: %w", sentinel)

		if !errors.Is(wrapped, sentinel) {
			t.Fatalf("errors.Is(%v, %v) = false: el sentinel tipado debe sobrevivir al wrap con %%w",
				wrapped, sentinel)
		}
		// The Code() contract is untouched by the retyping: transports branch on
		// the class, never on the prose.
		if got := sentinel.Code(); got != wantCode {
			t.Fatalf("Code() = %q, se esperaba %q", got, wantCode)
		}
		if sentinel.Message() == "" {
			t.Fatalf("el sentinel %q no lleva mensaje en español", wantCode)
		}
		// A sentinel is a *CallerError, so it renders its own message and needs no
		// unwrapping to be read.
		if got := wrapped.Error(); got != "resolver: "+sentinel.Message() {
			t.Fatalf("Error() = %q, se esperaba el mensaje del sentinel tras el contexto", got)
		}
	}

	// Sibling sentinels never match: errors.Is compares identity, so a broad
	// "any CallerError" match must not exist.
	if errors.Is(ErrMissingCallerID, ErrUnknownCaller) {
		t.Fatal("errors.Is(ErrMissingCallerID, ErrUnknownCaller) = true: dos sentinels distintos no son el mismo error")
	}
}
