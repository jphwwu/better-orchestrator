package local

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

func TestWorkerSoundsFollowThePreferenceAndPlayOncePerWindow(t *testing.T) {
	root := t.TempDir()
	t.Setenv(stateDirectoryEnv, root)
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, tuiSettingsFile), []byte(`{"context_warning_threshold":80}`), 0600); err != nil {
		t.Fatal(err)
	}

	var played []workerSound
	sounds := newWorkerSounds(t.Context(), func(_ context.Context, sound workerSound) error {
		played = append(played, sound)
		return nil
	})
	clock := time.Now()
	sounds.now = func() time.Time { return clock }

	// The preference is off until the user switches it on.
	sounds.attention(core.WorkerAttention{Kind: core.AttentionApproval, WorkerID: "worker_one"})
	sounds.finished(core.WorkerFinished{WorkerID: "worker_one", Status: "completed"})
	if len(played) != 0 {
		t.Fatalf("played %v while the preference is off", played)
	}

	settings, err := ReadTUISettings()
	if err != nil {
		t.Fatal(err)
	}
	enabled := settings
	enabled.WorkerSounds = true
	if _, err := UpdateTUISettings(settings, enabled); err != nil {
		t.Fatal(err)
	}

	// A running service reads the preference again for the next event.
	sounds.attention(core.WorkerAttention{Kind: core.AttentionApproval, WorkerID: "worker_one"})
	sounds.attention(core.WorkerAttention{Kind: core.AttentionQuestion, WorkerID: "worker_two"})
	sounds.attention(core.WorkerAttention{Kind: "something else", WorkerID: "worker_two"})
	sounds.finished(core.WorkerFinished{WorkerID: "worker_one", Status: "completed"})
	clock = clock.Add(2 * time.Second)
	sounds.finished(core.WorkerFinished{WorkerID: "worker_two", Status: "failed"})
	clock = clock.Add(time.Second)
	sounds.finished(core.WorkerFinished{WorkerID: "worker_two", Status: "completed"})
	clock = clock.Add(time.Second)
	sounds.attention(core.WorkerAttention{Kind: core.AttentionQuestion, WorkerID: "worker_three"})

	want := []workerSound{soundNeedsYou, soundFinished, soundFinished, soundNeedsYou}
	if !slices.Equal(played, want) {
		t.Fatalf("played %v, want %v", played, want)
	}
}

func TestWorkerSoundsStaySilentWithoutAnErrorWhenThePlatformCannotPlay(t *testing.T) {
	root := t.TempDir()
	t.Setenv(stateDirectoryEnv, root)
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, tuiSettingsFile), []byte(`{"context_warning_threshold":80,"worker_sounds":true}`), 0600); err != nil {
		t.Fatal(err)
	}

	var output bytes.Buffer
	writer := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(writer) })

	attempts := 0
	sounds := newWorkerSounds(t.Context(), func(context.Context, workerSound) error {
		attempts++
		return errors.New("this platform cannot play a sound")
	})
	clock := time.Now()
	sounds.now = func() time.Time { return clock }

	sounds.attention(core.WorkerAttention{Kind: core.AttentionQuestion, WorkerID: "worker_one"})
	sounds.attention(core.WorkerAttention{Kind: core.AttentionApproval, WorkerID: "worker_two"})

	if attempts != 2 || output.String() != "" {
		t.Fatalf("got %d attempts and log %q; want both attempts, no error and no log", attempts, output.String())
	}
	if command := systemSoundCommand(t.Context(), workerSound("no such sound")); command != nil {
		t.Fatalf("a sound this platform does not know built the command %v", command.Args)
	}
}

func TestSystemSoundCommandCarriesOnlyThePlatformSound(t *testing.T) {
	command := systemSoundCommand(t.Context(), soundNeedsYou)
	if command == nil {
		t.Skip("this platform has no system sound for worker events")
	}

	if !slices.Equal(command.Args, []string{"/usr/bin/afplay", macSystemSounds[soundNeedsYou]}) {
		t.Fatalf("sound command = %v, want afplay with the platform sound only", command.Args)
	}
}

func TestSlowPlaybackAllowsNotificationsAndOtherSounds(t *testing.T) {
	root := t.TempDir()
	t.Setenv(stateDirectoryEnv, root)
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, tuiSettingsFile), []byte(`{"context_warning_threshold":80,"worker_sounds":true}`), 0600); err != nil {
		t.Fatal(err)
	}

	playing := make(chan workerSound, 3)
	release := make(chan struct{})
	defer close(release)
	sounds := newWorkerSounds(t.Context(), func(ctx context.Context, sound workerSound) error {
		playing <- sound
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	})
	delivered := make(chan struct{}, 1)
	announce := sounds.withDesktopNotification(func(core.WorkerAttention) { delivered <- struct{}{} })
	go announce(core.WorkerAttention{Kind: core.AttentionQuestion})
	select {
	case <-delivered:
	case <-time.After(time.Second):
		t.Fatal("notification waited for playback")
	}
	select {
	case <-playing:
	case <-time.After(time.Second):
		t.Fatal("missing attention sound")
	}

	go sounds.finished(core.WorkerFinished{})
	select {
	case got := <-playing:
		if got != soundFinished {
			t.Fatalf("second sound was %s", got)
		}
	case <-time.After(time.Second):
		t.Fatal("finished sound waited for attention playback")
	}
}
