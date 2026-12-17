// Package providerquota reads the account quotas of OpenCode Go and
// OpenRouter from their official HTTP endpoints. The caller passes the API
// key; nothing here stores or logs it, and no error carries it or the body of
// an answer.
package providerquota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Endpoints the readers ask.
const (
	OpenCodeGoUsageURL = "https://opencode.ai/inference/go/v1/usage"
	OpenRouterKeyURL   = "https://openrouter.ai/api/v1/key"
	OpenRouterCredsURL = "https://openrouter.ai/api/v1/credits"
)

// maxAnswer bounds one answer; a usage answer is a few hundred bytes.
const maxAnswer = 256 << 10

// ErrRejected says the provider refused the key (HTTP 401 or 403).
var ErrRejected = errors.New("the provider refused the key")

// ErrShape says the answer does not have a shape this build reads.
var ErrShape = errors.New("the answer has a shape this build does not read")

// StatusError is an HTTP status other than 200, 401 and 403.
type StatusError struct{ Status int }

func (e StatusError) Error() string { return fmt.Sprintf("the provider answered HTTP %d", e.Status) }

// Client asks the providers. A test replaces HTTP with a fake transport.
type Client struct {
	HTTP *http.Client
	// URLs of the endpoints; empty fields use the official ones.
	OpenCodeGoUsage, OpenRouterKey, OpenRouterCredits string
}

func (c Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// get asks url with the key as bearer token and decodes the JSON answer.
func (c Client) get(ctx context.Context, url, key string, into any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return errors.New("the request could not be built")
	}
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Accept", "application/json")

	response, err := c.httpClient().Do(request)
	if err != nil {
		// The error of the transport names the URL and the cause, never a
		// header; it is still reduced to its kind here.
		if ctx.Err() != nil {
			return fmt.Errorf("the provider did not answer in time: %w", ctx.Err())
		}
		return NetworkError{}
	}
	defer response.Body.Close()

	switch {
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		return ErrRejected
	case response.StatusCode != http.StatusOK:
		return StatusError{Status: response.StatusCode}
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, maxAnswer+1))
	if err != nil || len(body) > maxAnswer {
		return NetworkError{}
	}
	if err := json.Unmarshal(body, into); err != nil {
		return ErrShape
	}

	return nil
}

// NetworkError says the provider could not be reached or the answer broke off.
type NetworkError struct{}

func (NetworkError) Error() string { return "the provider could not be reached" }
