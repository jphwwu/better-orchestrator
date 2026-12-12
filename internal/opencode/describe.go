package opencode

import (
	"strconv"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// Describe says what an OpenCode worker offers for the installed version,
// read from opencode --version. Send now depends on it: OpenCode 2.5 offers
// ACP steering and says so in its initialize answer, 2.4 does not. A version
// that is not known or not recognized leaves it to the open session, whose
// handshake is the final word (SendNowUnavailable).
func (b Backend) Describe(version string, role worker.Role, _ worker.Host) worker.Capabilities {
	keeps := worker.Yes("OpenCode answers session/cancel and takes the next prompt in the same session; a cancel it does not answer in time ends the process, and the first cancel confirms it")
	return worker.Capabilities{
		SendNow:            sendNowByVersion(version),
		InterruptAndSend:   keeps,
		CancelKeepsSession: keeps,
		Questions:          worker.Yes("OpenCode asks through ACP elicitation"),
		Approvals:          worker.AskApprovals(role),
		SimulatorTests:     worker.SimulatorTestsOfCodexWriters(false, role),
		TestDatabase:       worker.TestDatabase(role),
		Network:            networkCapability(role),
		MCPServers: worker.NoStartOptionFor("MCP servers",
			"the worker configuration denies them, apart from the service's GitHub read tool and its OpenCode 2.5 shell tool"),
		Skills: worker.NoStartOptionFor("skills", "the worker configuration denies skill use and external skills"),
	}
}

func networkCapability(role worker.Role) worker.Capability {
	if role != worker.Writing {
		return worker.No("a read-only worker has no tool that reaches the network")
	}
	return worker.Yes("a command or web fetch that visibly needs the network asks for an approval (ask_approvals); the host sandbox has no network")
}

// sendNowByVersion maps the OpenCode version to Send now: 2.5 and later offer
// ACP steering, 2.4 does not.
func sendNowByVersion(version string) worker.Capability {
	major, minor, ok := releaseOf(version)
	switch {
	case !ok:
		return worker.Unclear(worker.KnownAfterFirstRequest)
	case major > 2 || major == 2 && minor >= 5:
		return worker.Yes("OpenCode " + strconv.Itoa(major) + "." + strconv.Itoa(minor) + " offers ACP steering (" + steeringMethod + ")")
	default:
		return worker.No(noSteering)
	}
}

// releaseOf reads major and minor from the output of opencode --version,
// "2.5.1" or "opencode v2.5.1".
func releaseOf(output string) (major, minor int, ok bool) {
	version := strings.TrimPrefix(strings.TrimSpace(output), "opencode")
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	numbers := strings.SplitN(version, ".", 3)
	if len(numbers) < 2 {
		return 0, 0, false
	}

	major, errMajor := strconv.Atoi(numbers[0])
	minor, errMinor := strconv.Atoi(numbers[1])
	return major, minor, errMajor == nil && errMinor == nil
}
