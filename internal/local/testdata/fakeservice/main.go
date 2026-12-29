// Command fakeservice stands in for better-orchestrator in the tests of
// scripts/update-service.sh. It can hold off identity responses while a
// synthetic service is recovering and serves FAKE_WORKERS across conversations.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/local"
	"golang.org/x/sys/unix"
)

func main() {
	if len(os.Args) == 5 && os.Args[1] == "serve" && os.Args[2] == "--activate-checkout-build" {
		err := local.ActivateCheckoutBuild(context.Background(), os.Args[3], os.Args[4] == "true", os.Stdout, historyCheck)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			if errors.Is(err, local.ErrUpdateBusy) {
				os.Exit(2)
			}
			os.Exit(1)
		}
		return
	}
	switch strings.Join(os.Args[1:], " ") {
	case "serve":
		if err := serve(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "update --sync-skill":
		// This fixture has no installed skills.
		return
	case "version --json":
		_ = json.NewEncoder(os.Stdout).Encode(buildinfo.Current())
	case "serve --check-history":
		_ = historyCheck(context.Background(), os.Stdout)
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

func historyCheck(_ context.Context, out io.Writer) error {
	_, err := fmt.Fprintln(out, "Every record restores.")
	return err
}

func serve() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	dir, err := local.StateDirectory()
	if err != nil {
		return err
	}
	pid := os.Getpid()
	attempts, err := os.OpenFile(filepath.Join(dir, "launches"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(attempts, pid, time.Now().UnixNano())
	attempts.Close()
	if err != nil {
		return err
	}
	// Only the named main package fails to start, so that the build an update
	// installs can fail while the one it replaces still starts.
	if info, ok := debug.ReadBuildInfo(); ok && info.Path == os.Getenv("FAKE_FAILING_PACKAGE") {
		return errors.New("history recovery failed")
	}
	// Held here, this start can lose the service lock to a later one.
	if !waitForFile(ctx, os.Getenv("FAKE_LOCK_GATE")) {
		return nil
	}
	lock, err := os.OpenFile(filepath.Join(dir, "service.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.WriteFile(local.ServiceExecutablePath(dir), []byte(executable), 0600); err != nil {
		return err
	}
	if err := os.WriteFile(local.ServicePIDPath(dir), []byte(strconv.Itoa(pid)), 0600); err != nil {
		return err
	}
	socket := filepath.Join(dir, "coordinator.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(socket, 0600); err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /workers", func(w http.ResponseWriter, r *http.Request) {
		if workers := os.Getenv("FAKE_WORKERS"); workers != "" && r.URL.Query().Get("all") == "true" {
			fmt.Fprintln(w, workers)
			return
		}
		fmt.Fprintln(w, `{"workers":[]}`)
	})
	if buildID := os.Getenv("FAKE_SERVICE_BUILD_ID"); buildID != "" {
		var lost atomic.Int32
		drop, _ := strconv.Atoi(os.Getenv("FAKE_DROP_REPLIES"))
		mux.HandleFunc("GET /service", func(w http.ResponseWriter, r *http.Request) {
			if !waitForFile(r.Context(), os.Getenv("FAKE_READY_FILE")) {
				return
			}
			if int(lost.Add(1)) <= drop {
				panic(http.ErrAbortHandler)
			}
			_ = json.NewEncoder(w).Encode(local.ServiceIdentity{PID: pid, BuildID: buildID, Build: buildinfo.Current()})
		})
	}
	server := http.Server{Handler: mux}
	defer server.Close()
	stopped := make(chan error, 1)
	go func() { stopped <- server.Serve(listener) }()
	if stopFile := os.Getenv("FAKE_STOP_FILE"); stopFile != "" {
		go func() {
			if waitForFile(ctx, stopFile) {
				stop()
			}
		}()
	}
	select {
	case <-ctx.Done():
		if shutdown := os.Getenv("FAKE_SHUTDOWN_FILE"); shutdown != "" {
			if err := os.WriteFile(shutdown, nil, 0600); err != nil {
				return err
			}
			waitForFile(context.Background(), shutdown+".release")
		}
		return nil
	case err := <-stopped:
		return err
	}
}

func waitForFile(ctx context.Context, path string) bool {
	if path == "" {
		return true
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
}
