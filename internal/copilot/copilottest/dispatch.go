package copilottest

import (
	"errors"
	"fmt"
	"os"
	"time"
)

// DispatchTask is a synthetic writer fault used by the ACP and App Server
// fixtures. Both receive exactly the same task before and after the write.
const DispatchTask = "Hold this prompt without confirming it."

// HoldDispatch runs before the first prompt echo or response. The parent
// test controls the write and the runtime exit independently. The append
// log and file contents expose even a replay of the exact same task.
func HoldDispatch(commit func() error) error {
	parent := os.Getppid()
	exit := fmt.Sprintf(".dispatch-exit-%d", os.Getpid())
	appendText := func(path, text string) error {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = f.WriteString(text)
		return errors.Join(err, f.Close())
	}
	if err := appendText(".dispatch-prompts", fmt.Sprintln(os.Getpid())); err != nil {
		return err
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	limit := time.NewTimer(90 * time.Second)
	defer limit.Stop()
	written := false
	for {
		select {
		case <-limit.C:
			return errors.New("dispatch fixture timed out")
		case <-tick.C:
			if _, err := os.Stat(exit); err == nil || os.Getppid() != parent {
				return errors.New("dispatch fixture exited before confirmation")
			}
			if written {
				continue
			}
			if _, err := os.Stat(".dispatch-write"); os.IsNotExist(err) {
				continue
			} else if err != nil {
				return err
			}
			if err := appendText("shared.txt", "+write"); err != nil {
				return err
			}
			if commit != nil {
				if err := commit(); err != nil {
					return err
				}
			}
			written = true
			if err := os.WriteFile(".dispatch-written", nil, 0600); err != nil {
				return err
			}
		}
	}
}
