// Command fakeservice stands in for better-orchestrator in the tests of
// scripts/update-service.sh: "serve" runs until it is stopped, "list"
// prints no worker, "list --all" prints FAKE_WORKERS, the workers of another
// conversation, "serve --check-history" passes, and "serve --busy-workers" applies the real rule (local.BusyWorkers) to the
// list on stdin, like the real build.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
)

func main() {
	switch strings.Join(os.Args[1:], " ") {
	case "serve":
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
		<-stop
	case "serve --check-history":
		fmt.Println("Every record restores.")
	case "list":
		// The calling conversation owns no worker.
		fmt.Println(`{"workers":[]}`)
	case "list --all":
		fmt.Println(os.Getenv("FAKE_WORKERS"))
	case "serve --busy-workers":
		var workers core.WorkerList
		if err := json.NewDecoder(os.Stdin).Decode(&workers); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for _, line := range local.BusyWorkers(workers) {
			fmt.Println("  " + line)
		}
	default:
		fmt.Fprintln(os.Stderr, "fakeservice: unexpected arguments", os.Args[1:])
		os.Exit(1)
	}
}
