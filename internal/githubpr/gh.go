package githubpr

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/textproto"
	"os/exec"
	"slices"
	"strings"
)

func CLI() Client {
	return Client{Query: queryCLI}
}

func queryCLI(ctx context.Context, query string, variables map[string]any, result any) Status {
	payload, err := json.Marshal(struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}{query, variables})
	if err != nil {
		return Unavailable
	}

	command := exec.CommandContext(ctx, "gh", "api", "graphql", "--hostname", "github.com", "--method", "POST", "--include", "--input", "-")
	command.Dir = "/"
	command.Env = slices.DeleteFunc(command.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "GH_DEBUG=") })
	command.Env = append(command.Env, "GH_PROMPT_DISABLED=1", "NO_COLOR=1")
	command.Stdin = bytes.NewReader(payload)
	var stderr bytes.Buffer
	command.Stderr = &stderr

	output, err := command.Output()
	if errors.Is(err, exec.ErrNotFound) {
		return Unauthenticated
	}

	return decodeCLIResponse(output, stderr.String(), err, result)
}

func decodeCLIResponse(output []byte, diagnostic string, commandError error, result any) Status {
	reader := bufio.NewReader(bytes.NewReader(output))
	headers := textproto.NewReader(reader)
	statusLine, _ := headers.ReadLine()
	header, _ := headers.ReadMIMEHeader()

	var response struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	decodeError := json.NewDecoder(reader).Decode(&response)
	for _, failure := range response.Errors {
		switch failure.Type {
		case "NOT_FOUND":
			return Missing
		case "RATE_LIMITED":
			return RateLimited
		}

		diagnostic += "\n" + failure.Message
	}

	code := strings.Fields(statusLine)
	if len(code) > 1 {
		switch code[1] {
		case "429":
			return RateLimited
		case "401":
			return Unauthenticated
		case "403":
			if header.Get("X-RateLimit-Remaining") == "0" || header.Get("Retry-After") != "" {
				return RateLimited
			}
		case "404":
			return Missing
		}
	}

	if commandError != nil || decodeError != nil || len(response.Errors) > 0 || json.Unmarshal(response.Data, result) != nil {
		return failureStatus(diagnostic)
	}

	return Observed
}

func failureStatus(diagnostic string) Status {
	message := strings.ToLower(diagnostic)
	switch {
	case strings.Contains(message, "rate limit"), strings.Contains(message, "http 429"):
		return RateLimited
	case strings.Contains(message, "gh auth login"), strings.Contains(message, "bad credentials"),
		strings.Contains(message, "http 401"), strings.Contains(message, "authentication required"):
		return Unauthenticated
	case strings.Contains(message, "error connecting"), strings.Contains(message, "no such host"),
		strings.Contains(message, "network is unreachable"), strings.Contains(message, "connection refused"),
		strings.Contains(message, "i/o timeout"), strings.Contains(message, "connection reset"):
		return Offline
	default:
		return Unavailable
	}
}
