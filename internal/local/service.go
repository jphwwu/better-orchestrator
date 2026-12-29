package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"syscall"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/heavyslots"
	"github.com/jphwwu/better-orchestrator/internal/signin"
	"golang.org/x/sys/unix"
)

const stateDirectoryEnv = "BETTER_ORCHESTRATOR_STATE_DIR"

// alertsOffEnv, set to any value, keeps a service from showing macOS
// notifications and playing worker sounds. Test suites set it, because every
// service they start reads its own preferences and would reach the desktop.
const alertsOffEnv = "BETTER_ORCHESTRATOR_NO_ALERTS"

// signInCheckOffEnv, set to any value, keeps the service from checking the
// sign-in of a runtime before a start. Test suites set it, because their
// fixture runtimes answer no sign-in question and a real check would run the
// user's own programs.
const signInCheckOffEnv = "BETTER_ORCHESTRATOR_NO_SIGNIN_CHECK"

// workerAlerts returns the functions that tell the user about a worker that
// needs them or finished: a macOS notification and, with the preference on, a
// short sound. Both are nil when alertsOffEnv is set. shared is set for the
// shared service, the only one that writes the launcher script of the
// notification app.
func workerAlerts(ctx context.Context, label string, shared bool) (func(core.WorkerAttention), func(core.WorkerFinished)) {
	if os.Getenv(alertsOffEnv) != "" {
		return nil, nil
	}

	sounds := newWorkerSounds(ctx, playWorkerSound)
	attention := sounds.attention
	if goruntime.GOOS == "darwin" {
		attention = sounds.withDesktopNotification(workerAttentionNotifier(ctx, label, newMacNotifier(shared).display))
	}
	return attention, sounds.finished
}

// silenceThresholdEnv sets how long a worker's runtime can send nothing before
// the worker shows that the model provider stays silent, as a duration such
// as 90s. Zero turns the display off.
const silenceThresholdEnv = "BETTER_ORCHESTRATOR_SILENCE_THRESHOLD"

func silenceThreshold() time.Duration {
	value := os.Getenv(silenceThresholdEnv)
	if value == "" {
		return core.DefaultSilenceThreshold
	}

	threshold, err := time.ParseDuration(value)
	if err != nil || threshold < 0 {
		log.Printf("Ignoring %s=%q: use a duration such as 90s, or 0 to turn the display off", silenceThresholdEnv, value)
		return core.DefaultSilenceThreshold
	}

	return threshold
}

// stallLimitEnv sets how long a working request's runtime can send nothing
// before the request is stalled, as a duration such as 15m, for workers
// started without their own limit. Zero turns stalls off.
const stallLimitEnv = "BETTER_ORCHESTRATOR_STALL_LIMIT"

func stallLimit() time.Duration {
	value := os.Getenv(stallLimitEnv)
	if value == "" {
		return core.DefaultStallLimit
	}

	limit, err := time.ParseDuration(value)
	if err != nil || limit < 0 || limit > core.MaxStallLimit {
		log.Printf("Ignoring %s=%q: use a duration such as 15m, at most 24h, or 0 to turn stalls off", stallLimitEnv, value)
		return core.DefaultStallLimit
	}

	return limit
}

// checkTimeoutEnv sets the time limit of each check command of a writing
// worker, as a duration such as 15m.
const checkTimeoutEnv = "BETTER_ORCHESTRATOR_CHECK_TIMEOUT"

func checkTimeout() time.Duration {
	value := os.Getenv(checkTimeoutEnv)
	if value == "" {
		return core.DefaultCheckTimeout
	}

	limit, err := time.ParseDuration(value)
	if err != nil || limit <= 0 || limit > 24*time.Hour {
		log.Printf("Ignoring %s=%q: use a duration such as 15m, at most 24h", checkTimeoutEnv, value)
		return core.DefaultCheckTimeout
	}

	return limit
}

type role string

const (
	coordinator role = "coordinator"
	user        role = "tui"
)

const workerOwnerHeader = "X-Better-Orchestrator-Worker-Owner"
const workerOwnerSourceHeader = "X-Better-Orchestrator-Worker-Owner-Source"
const workerOwnerLabelHeader = "X-Better-Orchestrator-Worker-Owner-Label"

// ConversationRename is the TUI's request to label a conversation.
type ConversationRename struct {
	OwnerID string `json:"owner_id"`
	Label   string `json:"label"`
}

func requestWorkerOwner(r *http.Request) core.WorkerOwner {
	owner := core.WorkerOwner{
		OwnerID: r.Header.Get(workerOwnerHeader), OwnerLabel: r.Header.Get(workerOwnerLabelHeader),
	}
	if source := r.Header.Get(workerOwnerSourceHeader); owner.OwnerID != "" && (source == codexThreadSource || source == "claude-session") {
		owner.OwnerSource = source
	}
	return owner
}

// StateDirectory returns the shared service's state directory.
func StateDirectory() (string, error) {
	if dir := os.Getenv(stateDirectoryEnv); dir != "" {
		return filepath.Abs(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".better-orchestrator"), nil
}

// Serve runs the shared service in the state directory. Both the coordinating
// agent's CLI and MCP clients and the TUI connect to it.
func Serve(ctx context.Context, codexBinary string) error {
	dir, err := StateDirectory()
	if err != nil {
		return err
	}
	if err := ensurePrivateDirectory(dir); err != nil {
		return err
	}
	return host(ctx, dir, dir, codexBinary, "shared", true, nil)
}

func ensurePrivateDirectory(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	return checkPrivate(dir, os.ModeDir, 0700)
}

// host runs a service in dir. With coordinatorSocket, the coordinating agent
// reaches it through coordinator.sock. Otherwise run receives the service and
// is the only coordinating agent; the service stops when run returns.
func host(ctx context.Context, dir, stateRoot, codexBinary, sessionLabel string, coordinatorSocket bool, run func(context.Context, *core.Service) error) error {
	lock, err := acquireServiceLock(dir, unix.O_CREAT)
	if err != nil {
		if !coordinatorSocket && errors.Is(err, unix.EWOULDBLOCK) {
			return fmt.Errorf("lock orchestrator service: session %q already has a running owner: %w", filepath.Base(dir), err)
		}

		return fmt.Errorf("lock orchestrator service in %s: %w", dir, err)
	}
	defer lock.Close()
	listeners := map[role]registeredSocket{}
	defer func() {
		for _, listener := range listeners {
			listener.close()
		}
	}()
	actors := []role{user}
	if coordinatorSocket {
		actors = append([]role{coordinator}, actors...)
	}
	for _, actor := range actors {
		listener, err := registerSocket(dir, actor)
		if err != nil {
			return err
		}
		listeners[actor] = listener
	}
	// Register only after the lock and socket ownership checks succeeded.
	if coordinatorSocket {
		for _, path := range []string{ServicePIDPath(dir), ServiceExecutablePath(dir)} {
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if err := checkPrivateInfo(path, info, 0, 0600); err != nil {
				return err
			}
			if info.Sys().(*syscall.Stat_t).Nlink != 1 {
				return fmt.Errorf("keep %s: the registration file has another link", path)
			}
		}
		if err := writeServicePID(dir); err != nil {
			return err
		}
		if err := writeServiceExecutable(dir); err != nil {
			return err
		}
	}

	if !coordinatorSocket {
		// A private session logs to its MCP process's stderr. Keep the lines
		// in its own directory too, where diagnose finds them; the shared
		// service's output goes to service.log by its starter.
		defer teeLogToFile(filepath.Join(dir, "service.log"))()
	}

	serviceContext, cancel := context.WithCancel(ctx)
	defer cancel()
	newService := core.NewService
	if !coordinatorSocket {
		newService = core.NewSessionService
	}
	service, err := newService(serviceContext, dir, codexBinary, filepath.Join(stateRoot, "opencode-quota.json"))
	if err != nil {
		return err
	}
	// A repository's trusted commands are confirmed once for every session.
	service.SetTrustedCommandsFile(filepath.Join(stateRoot, "trusted-commands.json"))
	service.SetWorkerProfilesDirectory(stateRoot)
	service.SetSilenceThreshold(silenceThreshold())
	service.SetStallLimit(stallLimit())
	service.SetCheckTimeout(checkTimeout())
	// Every service of the state root shares the slots, so the limit holds
	// for the whole machine.
	slots, err := heavyslots.Open(filepath.Join(stateRoot, "heavy-slots"), heavyCommandLimit)
	if err != nil {
		return err
	}
	service.SetHeavySlots(slots)
	if os.Getenv(signInCheckOffEnv) == "" {
		service.SetSignInCheck(signin.NewChecker().Check)
	}
	service.SetVersionReader(runtimeVersionReader(codexBinary))
	// Every service of the state root shares what it reads of the plan limits.
	service.SetPlanLimitsFile(filepath.Join(stateRoot, core.PlanLimitsFileName))
	service.StartPlanLimitRefresh(planLimitsRefresh())
	service.SetCopilotQuotaSource(func(ctx context.Context) (copilotquota.Quota, error) {
		binary, err := copilotquota.Binary()
		if err != nil {
			return copilotquota.Quota{}, err
		}
		return copilotquota.Fetch(ctx, binary)
	})
	configureQuotaReads(service, codexBinary)
	service.StartFinishedWorkerMonitor(finishedWorkerDelay)
	label := sanitizeLabel(sessionLabel)
	if label == "" {
		label = filepath.Base(dir)
	}
	attention, finished := workerAlerts(serviceContext, label, coordinatorSocket)
	service.SetWorkerAttentionNotifier(attention)
	service.SetWorkerFinishedNotifier(finished)
	servers := make([]*http.Server, 0, len(actors))
	stopped := make(chan error, len(actors)+1)
	for _, actor := range actors {
		server := serverFor(service, actor)
		servers = append(servers, server)
		go func(listener *net.UnixListener) { stopped <- server.Serve(ownerListener{listener}) }(listeners[actor].listener)
	}
	if run != nil {
		go func() {
			err := run(serviceContext, service)
			if err == nil {
				err = http.ErrServerClosed
			}
			stopped <- err
		}()
	}

	select {
	case <-ctx.Done():
	case err = <-stopped:
	}
	cancel()
	for _, server := range servers {
		_ = server.Close()
	}
	service.WaitForShutdown()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func acquireServiceLock(dir string, create int) (*os.File, error) {
	return acquirePrivateLock(filepath.Join(dir, "service.lock"), create)
}

func acquirePrivateLock(path string, create int) (*os.File, error) {
	fd, err := unix.Open(path, create|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}

	lock := os.NewFile(uintptr(fd), path)
	opened, err := lock.Stat()
	if err != nil {
		lock.Close()
		return nil, err
	}
	if err := checkPrivateInfo(path, opened, 0, 0600); err != nil {
		lock.Close()
		return nil, err
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, err
	}
	if current, err := os.Lstat(path); err != nil || !os.SameFile(opened, current) {
		lock.Close()
		return nil, fmt.Errorf("service lock %s changed while it was opened", path)
	}

	return lock, nil
}

func serverFor(service *core.Service, actor role) *http.Server {
	mux := http.NewServeMux()
	identity := registerServiceIdentity(mux)
	if actor == coordinator {
		registerJointReview(mux, service, identity)
		registerGuide(mux, service)
		mux.HandleFunc("POST /workers/{workerID}/claim", func(w http.ResponseWriter, r *http.Request) {
			result, err := service.ClaimWorker(r.PathValue("workerID"), requestWorkerOwner(r))
			if err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			writeJSON(w, http.StatusOK, result)
		})
		mux.HandleFunc("GET /workers/{workerID}/wait-worktree", func(w http.ResponseWriter, r *http.Request) {
			result, err := service.WaitForWorktree(r.Context(), r.PathValue("workerID"), requestWorkerOwner(r).OwnerID)
			if err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			writeJSON(w, http.StatusOK, result)
		})
		registerWorkerProfiles(mux, service)
	}
	registerApprovals(mux, service, actor)
	registerWorkerClose(mux, service, actor)
	registerAttention(mux, service, actor)
	registerCleanup(mux, service, actor)
	registerWorktreeChanges(mux, service, actor)
	registerDiagnose(mux, service, actor)
	registerCapabilities(mux, service, actor)
	registerAccountQuotas(mux, service, actor)
	registerGitHubPR(mux, service, actor)
	registerModelSettings(mux, service, actor)
	registerRestart(mux, service, actor)
	registerRunWait(mux, service, actor)
	registerRunSubmit(mux, service, actor)
	startWorker := func(w http.ResponseWriter, r *http.Request) {
		if actor != coordinator {
			writeError(w, http.StatusForbidden, errors.New("only the coordinating agent can start workers"))
			return
		}

		var input core.StartInput
		if _, err := decodeRequestBody(w, r, &input, true); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if r.URL.Path != "/v5/workers" && (r.URL.Path == "/v4/workers") != (input.RequiredCases != nil) {
			writeError(w, http.StatusBadRequest, errors.New("required_cases requires the versioned required case start route"))
			return
		}
		if r.URL.Path != "/v5/workers" && input.RequiredCases == nil && (r.URL.Path == "/v3/workers") != (input.RunBudget != nil) {
			writeError(w, http.StatusBadRequest, errors.New("run_budget requires the budgeted start route"))
			return
		}
		if r.URL.Path == "/v2/workers" && !input.ProjectOnly {
			writeError(w, http.StatusBadRequest, errors.New("project_only is required on this route"))
			return
		}
		input.WorkerOwner = requestWorkerOwner(r)
		receipt, err := service.StartForCoordinator(input)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusAccepted, receipt)
	}
	mux.HandleFunc("POST /workers", startWorker)
	mux.HandleFunc("POST /v2/workers", startWorker)
	mux.HandleFunc("POST /v3/workers", startWorker)
	mux.HandleFunc("POST /v4/workers", startWorker)
	mux.HandleFunc("POST /v5/workers", startWorker)
	submit := func(w http.ResponseWriter, r *http.Request) {
		var body userSubmission
		var target any = &body.SubmitInput
		if actor == user {
			target = &body
		}
		if _, err := decodeRequestBody(w, r, target, true); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}

		input := body.SubmitInput
		sender := core.Coordinator
		if actor == user {
			sender = core.User
			input.MessageTarget = body.Expected
		} else {
			input.WorkerOwner = requestWorkerOwner(r)
		}

		receipt, err := service.Submit(input, sender)
		switch {
		case errors.Is(err, core.ErrWorkerNotFound):
			writeError(w, http.StatusNotFound, err)
		case err != nil:
			writeError(w, http.StatusBadRequest, err)
		default:
			writeJSON(w, http.StatusAccepted, receipt)
		}
	}
	mux.HandleFunc("POST /requests", submit)
	mux.HandleFunc("POST /v3/requests", submit)
	mux.HandleFunc("POST /workers/{workerID}/cancel", func(w http.ResponseWriter, r *http.Request) {
		// The socket and the owner header say who cancels; the user may
		// cancel any worker, a coordinating agent only its own.
		var options core.CancelOptions
		if _, err := decodeRequestBody(w, r, &options, true); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, err)
			return
		}

		var result core.CancelResult
		var err error
		if actor == user {
			result, err = service.Cancel(r.PathValue("workerID"), options)
		} else {
			result, err = service.CancelOwnedWorker(r.PathValue("workerID"), requestWorkerOwner(r), options)
		}
		switch {
		case errors.Is(err, core.ErrWorkerNotFound):
			writeError(w, http.StatusNotFound, err)
		case errors.Is(err, core.ErrWorkerCancelRefused):
			writeError(w, http.StatusForbidden, err)
		case err != nil:
			writeError(w, http.StatusInternalServerError, err)
		default:
			writeJSON(w, http.StatusOK, result)
		}
	})
	restart := func(w http.ResponseWriter, r *http.Request) {
		// As for cancel: the user may restart any worker's request, a
		// coordinating agent only its own.
		var input core.RestartInput
		if _, err := decodeRequestBody(w, r, &input, true); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		input.RequestID = r.PathValue("requestID")

		var result core.RestartResult
		var err error
		if actor == user {
			result, err = service.RestartRequest(r.Context(), input)
		} else {
			result, err = service.RestartOwnedRequest(r.Context(), input, requestWorkerOwner(r))
		}
		switch {
		case errors.Is(err, core.ErrRequestNotFound):
			writeError(w, http.StatusNotFound, err)
		case errors.Is(err, core.ErrRestartRefused):
			writeError(w, http.StatusConflict, err)
		case err != nil:
			writeError(w, http.StatusInternalServerError, err)
		default:
			writeJSON(w, http.StatusOK, result)
		}
	}
	mux.HandleFunc("POST /v2/requests/{requestID}/restart", restart)
	if actor == coordinator {
		mux.HandleFunc("POST /requests/{requestID}/restart", refuseLegacyDelivery)
	} else {
		mux.HandleFunc("POST /requests/{requestID}/restart", restart)
	}
	mux.HandleFunc("POST /findings/dismiss", func(w http.ResponseWriter, r *http.Request) {
		dismissFinding(w, r, service, actor)
	})
	mux.HandleFunc("POST /workers/rename", func(w http.ResponseWriter, r *http.Request) {
		var input core.RenameInput
		if _, err := decodeRequestBody(w, r, &input, true); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}

		result, err := service.RenameWorker(input)
		switch {
		case errors.Is(err, core.ErrWorkerNotFound):
			writeError(w, http.StatusNotFound, err)
		case err != nil:
			writeError(w, http.StatusBadRequest, err)
		default:
			writeJSON(w, http.StatusOK, result)
		}
	})
	if actor == user {
		// Only the TUI labels a conversation from outside: a coordinating
		// agent labels its own through the conversation label of start and
		// submit, so it cannot rename another conversation.
		mux.HandleFunc("POST /conversations/rename", func(w http.ResponseWriter, r *http.Request) {
			var input ConversationRename
			if _, err := decodeRequestBody(w, r, &input, true); err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}

			label, err := service.RenameConversation(input.OwnerID, input.Label)
			if err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			writeJSON(w, http.StatusOK, ConversationRename{OwnerID: input.OwnerID, Label: label})
		})
	}
	mux.HandleFunc("GET /workers", func(w http.ResponseWriter, r *http.Request) {
		all := r.URL.Query().Get("all") == "true"
		writeJSON(w, http.StatusOK, service.ListWorkers(requestWorkerOwner(r).OwnerID, all))
	})
	if actor == coordinator {
		mux.HandleFunc("GET /v2/workers/costs", func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			list, err := service.ListWorkerCosts(requestWorkerOwner(r).OwnerID, q.Get("all") == "true", q["change"])
			if err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			writeJSON(w, http.StatusOK, list)
		})
	}
	mux.HandleFunc("GET /workers/closed", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		writeJSON(w, http.StatusOK, service.ListClosedWorkers(requestWorkerOwner(r).OwnerID, query.Get("all") == "true", query.Get("run")))
	})
	// The TUI snapshot carries provider thinking and worker owner IDs.
	// A coordinator with another conversation's owner ID could receive its deliveries.
	if actor == user {
		mux.HandleFunc("GET /snapshot", func(w http.ResponseWriter, r *http.Request) {
			serveSnapshot(service, w, r)
		})
		mux.HandleFunc("GET "+workerOverviewPath, func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, service.WorkerOverview(r.URL.Query().Get("run")))
		})
	}
	status := func(w http.ResponseWriter, r *http.Request) {
		var result core.RequestStatus
		var err error
		if r.URL.Query().Get("reply_only") == "true" {
			result, err = service.Status(r.PathValue("requestID"))
		} else {
			result, err = service.InspectRequestStatus(r.Context(), r.PathValue("requestID"))
		}
		writeTargetedResult(w, r, result, err)
	}
	mux.HandleFunc("GET /v2/status/{requestID}", status)
	mux.HandleFunc("GET /status/{requestID}", status)
	waitOne := func(w http.ResponseWriter, r *http.Request) {
		var result core.RequestStatus
		var err error
		switch {
		case actor != coordinator:
			result, err = service.WaitStatus(r.Context(), r.PathValue("requestID"))
		case !confirms(r):
			writeError(w, http.StatusBadRequest, errWaitWithoutConfirm)
			return
		case r.URL.Query().Get("reply_only") == "true":
			// wait --reply: the end of the request, or its stall; questions
			// do not end this wait.
			options := ackOptions(r, core.WaitOptions{Stalls: true, IgnoreQuestions: true, ReplyOnly: true})
			if value := r.URL.Query().Get("stall"); value != "" {
				stall, err := time.ParseDuration(value)
				if err != nil || stall < 0 || stall > core.MaxStallLimit {
					writeError(w, http.StatusBadRequest, errors.New("stall must be a duration between 0 and 24h"))
					return
				}
				options.Stall = &stall
			}
			result, err = service.WaitRequests(r.Context(), []string{r.PathValue("requestID")}, requestWorkerOwner(r).OwnerID, false, options)
		default:
			result, err = service.WaitRequests(r.Context(), []string{r.PathValue("requestID")}, requestWorkerOwner(r).OwnerID, false,
				ackOptions(r, core.WaitOptions{}))
		}

		writeTargetedResult(w, r, result, err)
	}
	mux.HandleFunc("GET /v2/wait/{requestID}", waitOne)
	if actor == coordinator {
		mux.HandleFunc("GET /wait/{requestID}", refuseLegacyDelivery)
	} else {
		mux.HandleFunc("GET /wait/{requestID}", waitOne)
	}
	waitMany := func(w http.ResponseWriter, r *http.Request) {
		if !confirms(r) {
			writeError(w, http.StatusBadRequest, errWaitWithoutConfirm)
			return
		}
		options := ackOptions(r, core.WaitOptions{Stalls: true, ProgressChecks: r.URL.Query().Get("progress_checks") == "true"})
		if value := r.URL.Query().Get("stall"); value != "" {
			stall, err := time.ParseDuration(value)
			if err != nil || stall < 0 || stall > core.MaxStallLimit {
				writeError(w, http.StatusBadRequest, errors.New("stall must be a duration between 0 and 24h"))
				return
			}
			options.Stall = &stall
		}
		var ids []string
		for id := range strings.SplitSeq(r.URL.Query().Get("ids"), ",") {
			if id = strings.TrimSpace(id); id != "" {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			writeError(w, http.StatusBadRequest, errors.New("name at least one request ID in ids"))
			return
		}

		result, err := service.WaitRequests(r.Context(), ids, requestWorkerOwner(r).OwnerID, false, options)
		writeRequest(w, result.CoordinatorResult(includeToolGroups(r)), err)
	}
	if actor == coordinator {
		mux.HandleFunc("GET /v2/waits", waitMany)
		mux.HandleFunc("GET /waits", refuseLegacyDelivery)
		mux.HandleFunc("POST /v2/deliveries/ack", func(w http.ResponseWriter, r *http.Request) {
			var ack core.DeliveryAck
			if err := json.NewDecoder(r.Body).Decode(&ack); err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			writeRequest(w, ack, service.AckDelivery(r.Header.Get(workerOwnerHeader), false, ack.AckID))
		})
		waitAny := func(w http.ResponseWriter, r *http.Request) {
			if !confirms(r) {
				writeError(w, http.StatusBadRequest, errWaitWithoutConfirm)
				return
			}
			debounce, err := debounceQuery(r)
			if err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			bundle, err := service.WaitAnyBundleForClient(r.Context(), r.Header.Get(workerOwnerHeader), r.URL.Query().Get("ack"), debounce,
				r.URL.Query().Get("progress_checks") == "true")
			writeRequest(w, bundleResponse(bundle, includeToolGroups(r)), err)
		}
		mux.HandleFunc("POST /v2/deliveries/wait", waitAny)
		mux.HandleFunc("POST /deliveries/wait", waitAny)
	}

	return &http.Server{Handler: mux, ReadTimeout: 5 * time.Second}
}

// The previous targeted routes sent confirm=true for questions and stalls
// but could not acknowledge results. Refuse them before applying any ack.
func refuseLegacyDelivery(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusBadRequest, errWaitWithoutConfirm)
}

func confirms(r *http.Request) bool {
	return r.URL.Query().Get("confirm") == "true"
}

var errWaitWithoutConfirm = errors.New("this client is older than the shared service and cannot confirm what a wait returns under the current delivery contract. " +
	"Nothing was changed, delivered or confirmed. Load the current build: " +
	buildinfo.HarnessHints([]string{buildinfo.HarnessClaudeCode, buildinfo.HarnessCodex, buildinfo.HarnessCopilot}) +
	" From a shell, run the better-orchestrator binary the service runs.")

// ackOptions adds the client's ack to a wait's options.
func ackOptions(r *http.Request, options core.WaitOptions) core.WaitOptions {
	options.Ack = r.URL.Query().Get("ack")
	return options
}

// BundleResponse is the answer of a wait for any reply to a client that
// confirms: one delivery bundle. An older service answers with the bare list
// of results instead.
type BundleResponse struct {
	BundleID string                    `json:"bundle_id"`
	Repeat   bool                      `json:"repeat,omitempty"`
	Results  []core.CoordinatorRequest `json:"results"`
}

func bundleResponse(bundle core.DeliveryBundle, includeToolGroups bool) BundleResponse {
	response := BundleResponse{BundleID: bundle.ID, Repeat: bundle.Repeat, Results: make([]core.CoordinatorRequest, 0, len(bundle.Statuses))}
	for _, status := range bundle.Statuses {
		response.Results = append(response.Results, status.CoordinatorBundleResult(includeToolGroups))
	}
	return response
}

func writeTargetedResult(w http.ResponseWriter, r *http.Request, result core.RequestStatus, err error) {
	if r.URL.Query().Get("reply_only") == "true" {
		writeRequest(w, textReply(result), err)
		return
	}
	writeRequest(w, result.CoordinatorResult(includeToolGroups(r)), err)
}

func includeToolGroups(r *http.Request) bool {
	return r.URL.Query().Get("include_tool_groups") == "true"
}

func writeRequest(w http.ResponseWriter, request any, err error) {
	switch {
	case errors.Is(err, context.Canceled):
		// The call was cut short because its client left or the service is
		// stopping. Closing the connection without an answer lets a client that
		// is still there see the loss, instead of an error that reads like a
		// refusal of the call.
		panic(http.ErrAbortHandler)
	case errors.Is(err, core.ErrRequestNotFound):
		writeError(w, http.StatusNotFound, err)
	case errors.Is(err, core.ErrNoConversation), errors.Is(err, core.ErrUnknownAck), errors.Is(err, core.ErrRunWaitInput), errors.Is(err, core.ErrProgressCheckClient):
		writeError(w, http.StatusBadRequest, err)
	case errors.Is(err, core.ErrNoOwnedWorkers), errors.Is(err, core.ErrNoRunWorkers), errors.Is(err, core.ErrNoSessionWorkers):
		writeError(w, http.StatusConflict, err)
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, err)
	default:
		writeJSON(w, http.StatusOK, request)
	}
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// decodeRequestBody decodes one JSON request body of at most 1 MiB into
// target, refusing unknown fields when refuseUnknown is set; every route of
// this package refuses them except the TUI's question answers. It returns
// the decoder for a handler that reads more after the first value; the
// others drop it. The handler keeps its own error answer.
func decodeRequestBody(w http.ResponseWriter, r *http.Request, target any, refuseUnknown bool) (*json.Decoder, error) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if refuseUnknown {
		decoder.DisallowUnknownFields()
	}
	return decoder, decoder.Decode(target)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func socketPath(dir string, actor role) string {
	return filepath.Join(dir, string(actor)+".sock")
}

// maxSocketPath is the longest Unix socket path the platform accepts:
// sockaddr_un.sun_path holds 104 bytes on macOS and 108 on Linux, including
// the terminating NUL.
var maxSocketPath = map[string]int{"darwin": 103, "linux": 107}

func listen(dir string, actor role) (*net.UnixListener, error) {
	path := socketPath(dir, actor)
	if limit, known := maxSocketPath[goruntime.GOOS]; known && len(path) > limit {
		return nil, fmt.Errorf("socket path %s is %d bytes, longer than the %d bytes this system allows; set %s to a shorter directory",
			path, len(path), limit, stateDirectoryEnv)
	}

	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = fmt.Errorf("a socket path already exists at %s", path)
		}
		return nil, err
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func checkPrivate(path string, fileType os.FileMode, permissions os.FileMode) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}

	return checkPrivateInfo(path, info, fileType, permissions)
}

func checkPrivateInfo(path string, info os.FileInfo, fileType os.FileMode, permissions os.FileMode) error {
	owner := int(info.Sys().(*syscall.Stat_t).Uid)
	if owner != os.Geteuid() || info.Mode().Type() != fileType || info.Mode().Perm() != permissions {
		return fmt.Errorf("%s must be owned by the current account with permissions %04o", path, permissions)
	}
	return nil
}

type ownerListener struct {
	*net.UnixListener
}

func (l ownerListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		if isOwner(conn) {
			return conn, nil
		}
		conn.Close()
	}
}

func isOwner(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}

	var owner bool
	err = raw.Control(func(fd uintptr) {
		uid, err := peerUID(int(fd))
		owner = err == nil && uid == uint32(os.Geteuid())
	})
	return err == nil && owner
}
