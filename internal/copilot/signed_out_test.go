package copilot

import (
	"errors"
	"strings"
	"testing"
)

func TestStartupErrorNamesTheLoginCommandWhenSignedOut(t *testing.T) {
	session := &Session{}
	signedOut := session.startupError("session/new", t.Context(), &rpcError{Code: -32000, Message: "Authentication required"})
	if !strings.Contains(signedOut.Error(), "run copilot login") {
		t.Errorf("signed out = %v, want the login command", signedOut)
	}
	var refused *rpcError
	if !errors.As(signedOut, &refused) {
		t.Errorf("signed out = %v, want Copilot's own answer in it", signedOut)
	}
	if other := session.startupError("session/new", t.Context(), &rpcError{Code: -32000, Message: "Internal error"}); strings.Contains(other.Error(), "copilot login") {
		t.Errorf("another refusal = %v, want no login hint", other)
	}
}
