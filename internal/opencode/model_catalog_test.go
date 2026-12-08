package opencode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// scriptedModelCheck is a scripted OpenCode ACP process. It offers the models in
// accepted, gives every model but "local/plain" the efforts low and high, and
// logs each request line so a test can see what was sent.
func scriptedModelCheck(t *testing.T, accepted string, behavior string) (script, log string) {
	t.Helper()

	log = filepath.Join(t.TempDir(), "requests.log")
	script = `
LOG='` + log + `'
model=local/default
effort=low
config() {
	printf '{"configOptions":[{"id":"model","currentValue":"%s"}' "$model"
	if [ "$model" != local/plain ]; then
		printf ',{"id":"effort","currentValue":"%s","options":[{"value":"default"},{"value":"low"},{"value":"high"}]}' "$effort"
	fi
	printf ']'
}
` + behavior + `
while IFS= read -r line; do
	printf '%s\n' "$line" >> "$LOG"
	id=$(printf '%s' "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')
	value=$(printf '%s' "$line" | sed 's/.*"value":"\([^"]*\)".*/\1/')
	case "$line" in
	*'"method":"initialize"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1}}\n' "$id" ;;
	*'"method":"session/new"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses_check",%s}}\n' "$id" "$(config | sed 's/^{//; s/}$//')" ;;
	*'"configId":"model"'*)
		case " ` + accepted + ` " in
		*" $value "*) model=$value; printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$(config)}" ;;
		*) printf '{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"Model not found: %s"}}\n' "$id" "$value" ;;
		esac ;;
	*'"configId":"effort"'*) effort=$value; printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$(config)}" ;;
	*'"method":"session/delete"'*) printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id" ;;
	*) printf '{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"unexpected"}}\n' "$id" ;;
	esac
done
`
	return script, log
}

// checkedSession starts script as an OpenCode process whose runtime
// directory is removed through cleanup, like a launched one.
func checkedSession(t *testing.T, ctx context.Context, script string) (*Session, string) {
	t.Helper()

	directory := t.TempDir()
	session, err := startProcess(ctx, exec.CommandContext(ctx, "/bin/sh", "-c", script), directory)
	if err != nil {
		t.Fatal(err)
	}
	session.cleanup = func() { _ = os.RemoveAll(directory) }
	return session, directory
}

func TestModelCheckSelectsSettingsLikeAWorkerStart(t *testing.T) {
	for _, tt := range []struct {
		model, effort, want string
	}{
		{"local/fast", "high", ""},
		{"local/fast", "low", ""},
		{"local/fast", "", ""},
		{"local/fast", "default", ""},
		{"", "high", ""},
		{"local/plain", "", ""},
		{"local/plain", "high", "does not offer reasoning effort variants"},
		{"local/fast", "extreme", "unsupported reasoning effort"},
		{"local/unknown", "", "OpenCode rejected the model \"local/unknown\" over ACP"},
		{"local/unknown", "high", "Model not found: local/unknown"},
	} {
		t.Run(tt.model+"/"+tt.effort, func(t *testing.T) {
			script, log := scriptedModelCheck(t, "local/fast local/plain", "")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			session, directory := checkedSession(t, ctx, script)
			settings := worker.ModelSettings{Model: tt.model, Effort: tt.effort}

			_, err := session.checkSettings(ctx, WorkerPolicy{Checkout: t.TempDir()}, tt.model, settings)
			session.Close()

			if (err == nil) != (tt.want == "") || (err != nil && !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("check error = %v, want %q", err, tt.want)
			}
			if tt.want != "" && !strings.Contains(err.Error(), "over ACP") && !strings.Contains(err.Error(), "does not offer") {
				t.Fatalf("error %q does not say OpenCode rejected it over ACP", err)
			}
			requests, _ := os.ReadFile(log)
			if strings.Contains(string(requests), "session/prompt") {
				t.Fatalf("the check sent a prompt:\n%s", requests)
			}
			if !strings.Contains(string(requests), `"method":"session/delete"`) {
				t.Fatalf("the check left its session behind:\n%s", requests)
			}
			if _, statErr := os.Stat(directory); !os.IsNotExist(statErr) {
				t.Fatalf("the runtime directory remains: %v", statErr)
			}
			if session.process.ProcessState == nil {
				t.Fatal("the OpenCode process was not reaped")
			}
		})
	}
}

func TestModelCheckEndsWhenOpenCodeExitsOrStaysSilent(t *testing.T) {
	for name, tt := range map[string]struct {
		behavior string
		timeout  time.Duration
	}{
		"exits":  {"exit 0", 10 * time.Second},
		"silent": {"sleep 30", 300 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			script, _ := scriptedModelCheck(t, "local/fast", tt.behavior)
			ctx, cancel := context.WithTimeout(t.Context(), tt.timeout)
			defer cancel()
			session, directory := checkedSession(t, ctx, script)

			_, err := session.checkSettings(ctx, WorkerPolicy{Checkout: t.TempDir()}, "local/fast", worker.ModelSettings{Model: "local/fast"})
			session.Close()

			if err == nil {
				t.Fatal("the check passed without an answer from OpenCode")
			}
			if _, statErr := os.Stat(directory); !os.IsNotExist(statErr) {
				t.Fatalf("the runtime directory remains: %v", statErr)
			}
			if session.process.ProcessState == nil {
				t.Fatal("the OpenCode process was not reaped")
			}
		})
	}
}

func TestWorkerStartAndModelCheckAgreeOnEverySetting(t *testing.T) {
	for _, model := range []string{"", "local/fast", "local/plain", "local/unknown"} {
		for _, effort := range []string{"", "default", "low", "high", "extreme"} {
			t.Run(model+"/"+effort, func(t *testing.T) {
				run := func(apply func(*Session, context.Context) error) error {
					script, _ := scriptedModelCheck(t, "local/fast local/plain", "")
					ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
					defer cancel()
					session, _ := checkedSession(t, ctx, script)
					defer session.Close()
					return apply(session, ctx)
				}
				policy := WorkerPolicy{Checkout: t.TempDir()}

				started := run(func(s *Session, ctx context.Context) error {
					return s.initialize(ctx, policy, model, effort, "", nil)
				})
				checked := run(func(s *Session, ctx context.Context) error {
					_, err := s.checkSettings(ctx, policy, model, worker.ModelSettings{Model: model, Effort: effort})
					return err
				})

				if (started == nil) != (checked == nil) {
					t.Fatalf("worker start = %v, reviewer check = %v", started, checked)
				}
			})
		}
	}
}
