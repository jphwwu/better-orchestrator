package worker

import (
	"slices"
	"sync"
	"testing"
)

func TestRegistryReadsDuringReplacement(t *testing.T) {
	registry := NewRegistry()
	type adapter struct{ Backend }
	first, second := &adapter{}, &adapter{}
	registry.Register(Codex, first)
	registry.Register("unavailable", nil)
	start := make(chan struct{})
	var group sync.WaitGroup
	group.Go(func() {
		<-start
		for range 1000 {
			registry.Register(Codex, second)
			registry.Register(OpenCode, first)
		}
	})
	group.Go(func() {
		<-start
		for range 1000 {
			if got := registry.Registered(Codex); got != first && got != second {
				t.Errorf("registered adapter = %v", got)
				return
			}
			if got := registry.Runtimes(); !slices.Equal(got, []Runtime{Codex}) && !slices.Equal(got, []Runtime{Codex, OpenCode}) {
				t.Errorf("runtime order = %v", got)
				return
			}
		}
	})
	close(start)
	group.Wait()
	if got := registry.Runtimes(); !slices.Equal(got, []Runtime{Codex, OpenCode}) || registry.Registered(Codex) != second {
		t.Fatalf("replacement lost or runtime order changed: %v", got)
	}
}
