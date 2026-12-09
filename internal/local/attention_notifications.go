package local

import (
	"context"
	"log"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// NotificationTitle is the title of every notification about a worker.
const NotificationTitle = "Better Orchestrator"

func workerAttentionNotifier(ctx context.Context, sessionLabel string, display func(context.Context, Notification) error) func(core.WorkerAttention) {
	var reportFailure sync.Once
	return func(event core.WorkerAttention) {
		// A connected TUI raises the notification through its terminal.
		if event.ShownByTUI {
			return
		}
		settings, err := ReadTUISettings()
		if err != nil || settings.DesktopNotificationsDisabled || ctx.Err() != nil {
			return
		}

		text, ok := AttentionNotificationText(event, sessionLabel)
		if !ok {
			return
		}

		notification := Notification{Title: NotificationTitle, Body: text, Created: time.Now(), HostApp: event.HostApp, TUIOpen: event.TUIOpen}
		if err := display(ctx, notification); err != nil && ctx.Err() == nil {
			reportFailure.Do(func() { log.Printf("Show macOS worker notification: %v", err) })
		}
	}
}

// AttentionNotificationText is the notification text for a worker that waits
// for the user: "<worker> in <session> needs approval." or "… has a
// question." Labels lose control characters, so the text is safe to put into
// a script argument or a terminal escape sequence. sessionLabel names the
// service when the worker has no owner label. ok is false for other events.
func AttentionNotificationText(event core.WorkerAttention, sessionLabel string) (text string, ok bool) {
	worker := sanitizeLabel(event.WorkerName)
	if worker == "" {
		worker = sanitizeLabel(event.WorkerID)
	}
	session := sanitizeLabel(event.OwnerLabel)
	if session == "" {
		session = sanitizeLabel(sessionLabel)
	}

	switch event.Kind {
	case core.AttentionApproval:
		return worker + " in " + session + " needs approval.", true
	case core.AttentionQuestion:
		return worker + " in " + session + " has a question.", true
	case core.AttentionStalled:
		return worker + " in " + session + " is stalled: no answer from the model provider.", true
	default:
		return "", false
	}
}

// sanitizeLabel makes untrusted text one safe line: control characters and
// whitespace become spaces, format characters go, and the ends are trimmed.
func sanitizeLabel(label string) string {
	return strings.TrimSpace(strings.Map(func(character rune) rune {
		switch {
		case unicode.IsControl(character), unicode.IsSpace(character):
			return ' '
		case unicode.Is(unicode.Cf, character):
			return -1
		default:
			return character
		}
	}, label))
}

func displayOsascriptNotification(ctx context.Context, title, body string) error {
	return macNotificationCommand(ctx, title, body).Run()
}

func macNotificationCommand(ctx context.Context, title, body string) *exec.Cmd {
	const script = `on run argv
	display notification (item 2 of argv) with title (item 1 of argv)
end run`
	return exec.CommandContext(ctx, "/usr/bin/osascript", "-e", script, "--", title, body)
}
