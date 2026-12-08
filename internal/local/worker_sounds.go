package local

import (
	"context"
	"os"
	"os/exec"
	goruntime "runtime"
	"sync"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/core"
)

// workerSound is the sound a worker event plays.
type workerSound string

const (
	soundNeedsYou workerSound = "needs-you"
	soundFinished workerSound = "finished"
)

const (
	// soundCooldown is how long events of the same kind share one sound.
	soundCooldown = 2 * time.Second
	// soundTimeout bounds one attempt to play a sound.
	soundTimeout = 5 * time.Second
)

// macSystemSounds are the system sounds of the platform, one for each worker
// sound. Better Orchestrator ships no audio file.
var macSystemSounds = map[workerSound]string{
	soundNeedsYou: "/System/Library/Sounds/Ping.aiff",
	soundFinished: "/System/Library/Sounds/Glass.aiff",
}

// workerSounds plays a short sound for the events the service announces, as
// long as the preference is on. Several events within soundCooldown play one
// sound, so a burst of requests cannot turn into a burst of noise.
type workerSounds struct {
	context context.Context
	play    func(context.Context, workerSound) error
	now     func() time.Time

	mu        sync.Mutex
	playbacks map[workerSound]soundPlayback
}

type soundPlayback struct {
	playing  bool
	nextPlay time.Time
}

func newWorkerSounds(ctx context.Context, play func(context.Context, workerSound) error) *workerSounds {
	return &workerSounds{context: ctx, play: play, now: time.Now, playbacks: make(map[workerSound]soundPlayback)}
}

func (s *workerSounds) withDesktopNotification(notify func(core.WorkerAttention)) func(core.WorkerAttention) {
	return func(event core.WorkerAttention) {
		go s.attention(event)
		notify(event)
	}
}

// attention plays the sound for a worker that starts waiting for the user.
func (s *workerSounds) attention(event core.WorkerAttention) {
	switch event.Kind {
	case core.AttentionApproval, core.AttentionQuestion:
		s.playOnce(soundNeedsYou)
	}
}

// finished plays the sound for a request that ended.
func (s *workerSounds) finished(core.WorkerFinished) {
	s.playOnce(soundFinished)
}

func (s *workerSounds) playOnce(sound workerSound) {
	// The preference is read for every event, so a running service picks up a
	// change without a restart.
	settings, err := ReadTUISettings()
	if err != nil || !settings.WorkerSounds || s.context.Err() != nil {
		return
	}

	s.mu.Lock()
	now := s.now()
	state := s.playbacks[sound]
	if state.playing || now.Before(state.nextPlay) {
		s.mu.Unlock()
		return
	}
	s.playbacks[sound] = soundPlayback{playing: true}
	s.mu.Unlock()

	// A platform without a way to play the sound stays silent: nothing is
	// logged and nothing fails.
	soundContext, cancel := context.WithTimeout(s.context, soundTimeout)
	defer cancel()
	err = s.play(soundContext, sound)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		delete(s.playbacks, sound)
		return
	}
	s.playbacks[sound] = soundPlayback{nextPlay: now.Add(soundCooldown)}
}

// playWorkerSound plays a system sound of the platform. A platform without a
// way to play it reports no error.
func playWorkerSound(ctx context.Context, sound workerSound) error {
	command := systemSoundCommand(ctx, sound)
	if command == nil {
		return nil
	}

	return command.Run()
}

// systemSoundCommand builds the command that plays a system sound of the
// platform, or nil when this platform has no way to play it. The command
// carries the fixed path of the sound and nothing a worker wrote.
func systemSoundCommand(ctx context.Context, sound workerSound) *exec.Cmd {
	path, known := macSystemSounds[sound]
	if goruntime.GOOS != "darwin" || !known {
		return nil
	}
	if _, err := os.Stat(path); err != nil {
		return nil
	}

	return exec.CommandContext(ctx, "/usr/bin/afplay", path)
}
