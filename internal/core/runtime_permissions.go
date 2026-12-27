package core

import (
	"fmt"
	"sync"
	"time"
)

// runtimePermissions are the permission requests a request's runtime waits
// for the service to answer (worker.Request.ObservePermission), in the order
// they opened. The runtime reports them also while the service's lock is
// held (an approval's answer), so they have their own lock, which is taken
// after the service's and never before it.
type runtimePermissions struct {
	mu   sync.Mutex
	open []runtimePermission
}

type runtimePermission struct {
	callbackID, tool string
}

// observe records that a permission request opened or was answered.
func (p *runtimePermissions) observe(callbackID, tool string, open bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, permission := range p.open {
		if permission.callbackID == callbackID {
			p.open = append(p.open[:i:i], p.open[i+1:]...)
			break
		}
	}
	if open {
		p.open = append(p.open, runtimePermission{callbackID: callbackID, tool: tool})
	}
}

// pending names the tool call of the oldest permission request still open,
// or "" when none is.
func (p *runtimePermissions) pending() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.open) == 0 {
		return ""
	}
	if tool := p.open[0].tool; tool != "" {
		return tool
	}
	return "an unnamed tool call"
}

// permissionWaitActivity words the activity of a worker whose runtime has
// sent nothing while it waits for the service to answer its permission
// request: not the model provider is silent, the runtime waits.
func permissionWaitActivity(runtime Runtime, tool string, quiet time.Duration) string {
	duration := fmt.Sprintf("%d s", int(quiet/time.Second))
	if quiet >= time.Minute {
		duration = fmt.Sprintf("%d min", int(quiet/time.Minute))
	}
	return fmt.Sprintf("%s sent nothing for %s: it waits for Better Orchestrator to answer its permission request for %s",
		runtime.Label(), duration, tool)
}
