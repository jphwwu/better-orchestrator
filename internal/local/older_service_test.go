package local

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/codex"
	"github.com/jphwwu/better-orchestrator/internal/core"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// The one table-driven test of the rule for an older shared service: every
// client method answers with the hint to update it when the service predates
// its route, except the two that keep a fallback (WaitFirst waits on each
// request, ServiceIdentity reports its unsupported build). A service without
// the route answers with the bare 404 of the router.
func TestClientMethodsAnswerTheUpdateHintOnAServiceWithoutTheirRoute(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	name := "renamed"
	cases := []struct {
		name  string
		actor role
		call  func(*Client, context.Context) error
	}{
		{"start", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.Start(ctx, core.StartInput{Repository: "/repo", Task: "x"})
			return err
		}},
		{"submit", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.Submit(ctx, core.SubmitInput{WorkerID: "worker_1", Task: "x"})
			return err
		}},
		{"submit run", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.SubmitRun(ctx, core.SubmitInput{WorkerID: "worker_1", Task: "x"})
			return err
		}},
		{"cancel", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.Cancel(ctx, "worker_1", core.CancelOptions{})
			return err
		}},
		{"restart", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.Restart(ctx, core.RestartInput{RequestID: "request_1", Model: "provider/model"})
			return err
		}},
		{"restart with model", user, func(c *Client, ctx context.Context) error {
			_, err := c.RestartWithModel(ctx, "worker_1", codex.ModelSettings{})
			return err
		}},
		{"retry failed request", user, func(c *Client, ctx context.Context) error {
			_, err := c.RetryFailedRequest(ctx, "worker_1")
			return err
		}},
		{"claim worker", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.ClaimWorker(ctx, "worker_1")
			return err
		}},
		{"rename worker", user, func(c *Client, ctx context.Context) error {
			_, err := c.RenameWorker(ctx, core.RenameInput{WorkerID: "worker_1", Name: &name})
			return err
		}},
		{"rename conversation", user, func(c *Client, ctx context.Context) error {
			_, err := c.RenameConversation(ctx, "owner", "label")
			return err
		}},
		{"list", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.List(ctx, false)
			return err
		}},
		{"list closed workers", user, func(c *Client, ctx context.Context) error {
			_, err := c.ListClosedWorkers(ctx, false, "")
			return err
		}},
		{"snapshot", user, func(c *Client, ctx context.Context) error {
			_, err := c.Snapshot(ctx)
			return err
		}},
		{"snapshot for run", user, func(c *Client, ctx context.Context) error {
			_, err := c.SnapshotForRun(ctx, "run")
			return err
		}},
		{"status", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.Status(ctx, "request_1", false)
			return err
		}},
		{"wait", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.Wait(ctx, "request_1", false)
			return err
		}},
		{"wait reply", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.WaitReply(ctx, "request_1", nil, "")
			return err
		}},
		{"wait any", coordinator, func(c *Client, ctx context.Context) error {
			c.workerOwner.OwnerID = "conversation"
			_, err := c.WaitAny(ctx, false, "", 0)
			return err
		}},
		{"wait run", coordinator, func(c *Client, ctx context.Context) error {
			c.workerOwner.OwnerID = "conversation"
			_, err := c.WaitRun(ctx, core.RunWaitInput{RunLabel: "run"})
			return err
		}},
		{"dismiss finding", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.DismissFinding(ctx, core.DismissFindingInput{RequestID: "request_1", FindingID: "finding_1", Reason: "x"})
			return err
		}},
		{"answer coordinator question", coordinator, func(c *Client, ctx context.Context) error {
			return c.AnswerCoordinatorQuestion(ctx, core.AnswerQuestionInput{RequestID: "request_1", Answers: worker.QuestionAnswers{}})
		}},
		{"answer question", user, func(c *Client, ctx context.Context) error {
			return c.AnswerQuestion(ctx, "question_1", worker.QuestionAnswers{})
		}},
		{"decline question", user, func(c *Client, ctx context.Context) error {
			return c.DeclineQuestion(ctx, "question_1")
		}},
		{"mark result read", user, func(c *Client, ctx context.Context) error {
			return c.MarkResultRead(ctx, "request_1")
		}},
		{"claim attention", user, func(c *Client, ctx context.Context) error {
			_, err := c.ClaimAttention(ctx, "attention_1")
			return err
		}},
		{"watch attention", user, func(c *Client, ctx context.Context) error {
			return c.WatchAttention(ctx, core.AttentionWatchOptions{}, func(core.WorkerAttention) {})
		}},
		{"watch worker conversation", user, func(c *Client, ctx context.Context) error {
			return c.WatchWorkerConversation(ctx, "worker_1")
		}},
		{"decide approval", user, func(c *Client, ctx context.Context) error {
			return c.DecideApproval(ctx, "approval_1", "approved")
		}},
		{"close idle worker", user, func(c *Client, ctx context.Context) error {
			_, err := c.CloseIdleWorkerResult(ctx, "worker_1")
			return err
		}},
		{"close worker", user, func(c *Client, ctx context.Context) error {
			_, err := c.CloseWorkerResult(ctx, "worker_1")
			return err
		}},
		{"close owned worker", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.CloseOwnedWorker(ctx, "worker_1")
			return err
		}},
		{"diagnose", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.Diagnose(ctx, "request_1")
			return err
		}},
		{"runtime capabilities", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.RuntimeCapabilities(ctx, core.RuntimeCapabilitiesInput{})
			return err
		}},
		{"list models", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.ListModels(ctx, core.ModelCatalogInput{})
			return err
		}},
		{"account quotas", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.AccountQuotas(ctx)
			return err
		}},
		{"worker model options", user, func(c *Client, ctx context.Context) error {
			_, err := c.WorkerModelOptions(ctx, "worker_1")
			return err
		}},
		{"queue worker model", user, func(c *Client, ctx context.Context) error {
			return c.QueueWorkerModel(ctx, "worker_1", codex.ModelSettings{})
		}},
		{"worktree changes", user, func(c *Client, ctx context.Context) error {
			_, err := c.WorktreeChanges(ctx, "worker_1")
			return err
		}},
		{"worktree change summary", user, func(c *Client, ctx context.Context) error {
			_, err := c.WorktreeChangeSummary(ctx, "worker_1")
			return err
		}},
		{"inspect request changes", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.InspectRequestChanges(ctx, "request_1", false)
			return err
		}},
		{"start independent review", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.StartIndependentReview(ctx, core.ReviewRequestInput{RequestID: "request_1"})
			return err
		}},
		{"inspect github pr", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.InspectGitHubPR(ctx, core.GitHubPRInput{WorkerID: "worker_1"})
			return err
		}},
		{"submit github feedback", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.SubmitGitHubFeedback(ctx, core.GitHubFeedbackInput{PR: "acme/app#1"})
			return err
		}},
		{"preview cleanup", user, func(c *Client, ctx context.Context) error {
			_, err := c.PreviewCleanup(ctx, "worker_1")
			return err
		}},
		{"remove worktree", user, func(c *Client, ctx context.Context) error {
			_, err := c.RemoveWorktree(ctx, "worker_1", "token")
			return err
		}},
		{"preview worker start", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.PreviewWorkerStart(ctx, core.WorkerStartOptions{})
			return err
		}},
		{"save worker profile", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.SaveWorkerProfile(ctx, core.WorkerProfileInput{Name: "profile"})
			return err
		}},
		{"edit worker profile", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.EditWorkerProfile(ctx, core.WorkerProfileInput{Name: "profile"})
			return err
		}},
		{"list worker profiles", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.ListWorkerProfiles(ctx)
			return err
		}},
		{"worker profile", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.WorkerProfile(ctx, "profile")
			return err
		}},
		{"remove worker profile", coordinator, func(c *Client, ctx context.Context) error {
			_, err := c.RemoveWorkerProfile(ctx, "profile")
			return err
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			client := clientForDirectory(t.TempDir(), test.actor)
			client.http.Transport = handlerTransport{http.NotFoundHandler()}
			if err := test.call(client, t.Context()); !errors.Is(err, errOlderService) {
				t.Fatalf("%s against a service without the route = %v, want the hint to update it", test.name, err)
			}
		})
	}
}

// The router of a current service answers a wrong method with a bare 405; the
// client methods always use the route's method, so a bare 405 reaches them
// only from a service that predates the route.
func TestClientMethodsTakeABare405AsAnOlderService(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	cases := []struct {
		name string
		call func(*Client, context.Context) error
	}{
		{"status", func(c *Client, ctx context.Context) error {
			_, err := c.Status(ctx, "request_1", false)
			return err
		}},
		{"restart", func(c *Client, ctx context.Context) error {
			_, err := c.Restart(ctx, core.RestartInput{RequestID: "request_1", Model: "provider/model"})
			return err
		}},
		{"watch attention", func(c *Client, ctx context.Context) error {
			return c.WatchAttention(ctx, core.AttentionWatchOptions{}, func(core.WorkerAttention) {})
		}},
		{"watch worker conversation", func(c *Client, ctx context.Context) error {
			return c.WatchWorkerConversation(ctx, "worker_1")
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			client := clientForDirectory(t.TempDir(), coordinator)
			client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusMethodNotAllowed)
			})}
			if err := test.call(client, t.Context()); !errors.Is(err, errOlderService) {
				t.Fatalf("%s against a bare 405 = %v, want the hint to update it", test.name, err)
			}
		})
	}
}

// The two methods with a fallback keep it: WaitFirst waits on each request
// through the older wait route, ServiceIdentity reports the unsupported build.
func TestWaitFirstAndServiceIdentityKeepTheirFallbacksOnAnOlderService(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	t.Run("wait first waits on each request", func(t *testing.T) {
		client := clientForDirectory(t.TempDir(), coordinator)
		client.http.Transport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/wait/request_1":
				writeJSON(w, http.StatusOK, core.RequestStatus{Request: core.Request{Receipt: core.Receipt{RequestID: "request_1"}, Status: "completed"}})
			default:
				http.NotFound(w, r)
			}
		})}

		result, err := client.WaitFirst(t.Context(), []string{"request_1"}, false, nil, "")
		if err != nil || result.RequestID != "request_1" || result.Status != "completed" {
			t.Fatalf("wait first on an older service = %+v, %v; want the older wait route's answer", result, err)
		}
	})
	t.Run("service identity reports its build unsupported", func(t *testing.T) {
		client := clientForDirectory(t.TempDir(), coordinator)
		client.http.Transport = handlerTransport{http.NotFoundHandler()}

		if _, err := client.ServiceIdentity(t.Context()); !errors.Is(err, ErrServiceBuildUnsupported) {
			t.Fatalf("service identity on an older service = %v, want the unsupported build", err)
		}
	})
}

// A real "not found" of a current route carries a message, so it keeps that
// message and is never shown as an older service.
func TestARealNotFoundIsNeverTheOlderServiceHint(t *testing.T) {
	t.Setenv(autostartEnv, "1")
	t.Setenv("BETTER_ORCHESTRATOR_NO_ALERTS", "1")
	service, err := core.NewService(t.Context(), t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	coordinatorClient := clientForDirectory(t.TempDir(), coordinator)
	coordinatorClient.http.Transport = handlerTransport{serverFor(service, coordinator).Handler}
	tuiClient := clientForDirectory(t.TempDir(), user)
	handler := http.NewServeMux()
	handler.Handle("/", serverFor(service, user).Handler)
	// Attention has no ID to look up, so supply a 404 with a message.
	handler.HandleFunc("GET /attention", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, errors.New("attention feed not found"))
	})
	tuiClient.http.Transport = handlerTransport{handler}

	cases := []struct {
		name   string
		client *Client
		call   func(*Client, context.Context) error
		want   string
	}{
		{"status", coordinatorClient, func(c *Client, ctx context.Context) error {
			_, err := c.Status(ctx, "request_unknown", false)
			return err
		}, "request not found"},
		{"wait", coordinatorClient, func(c *Client, ctx context.Context) error {
			_, err := c.WaitFirst(ctx, []string{"request_unknown"}, false, nil, "")
			return err
		}, "request not found"},
		{"cancel", coordinatorClient, func(c *Client, ctx context.Context) error {
			_, err := c.Cancel(ctx, "worker_unknown", core.CancelOptions{})
			return err
		}, "worker not found"},
		{"watch attention", tuiClient, func(c *Client, ctx context.Context) error {
			return c.WatchAttention(ctx, core.AttentionWatchOptions{}, func(core.WorkerAttention) {})
		}, "attention feed not found"},
		{"watch worker conversation", tuiClient, func(c *Client, ctx context.Context) error {
			return c.WatchWorkerConversation(ctx, "worker_unknown")
		}, "worker not found"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			err := test.call(test.client, t.Context())
			if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "older build") {
				t.Fatalf("%s on a real not found = %v, want %q", test.name, err, test.want)
			}
		})
	}
}
