package service

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/gofiber/fiber/v3"
	"github.com/st3fan/masscanr/internal/backend"
	"github.com/st3fan/masscanr/internal/backend/registry"
	"github.com/st3fan/masscanr/internal/cloud"
	"github.com/st3fan/masscanr/internal/controller"
	"github.com/st3fan/masscanr/internal/scan"
	"github.com/st3fan/masscanr/internal/scanfile"
)

type stopStage struct {
	name    string
	entered chan struct{}
	release chan struct{}
	reached atomic.Bool
}

func (s *stopStage) wait(ctx context.Context, stage string) error {
	if stage != s.name || !s.reached.CompareAndSwap(false, true) {
		return nil
	}
	close(s.entered)
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type stopProvider struct {
	*providerFixture
	stage *stopStage
}

func (p stopProvider) Create(ctx context.Context, spec cloud.Spec) (cloud.Worker, error) {
	if err := p.stage.wait(ctx, "creating"); err != nil {
		return cloud.Worker{}, err
	}
	return p.providerFixture.Create(ctx, spec)
}

func (p stopProvider) Get(ctx context.Context, id string) (cloud.Worker, error) {
	if err := p.stage.wait(ctx, "booting"); err != nil {
		return cloud.Worker{}, err
	}
	return p.providerFixture.Get(ctx, id)
}

func (p stopProvider) List(ctx context.Context, runID string) ([]cloud.Worker, error) {
	workers, err := p.providerFixture.List(ctx, runID)
	return slices.DeleteFunc(workers, func(worker cloud.Worker) bool {
		return !slices.Contains(worker.Tags, "masscanr-run-"+runID)
	}), err
}

func (p stopProvider) Delete(ctx context.Context, worker cloud.Worker, runID string) error {
	if err := p.stage.wait(ctx, "cleaning up"); err != nil {
		return err
	}
	return p.providerFixture.Delete(ctx, worker, runID)
}

type stopRunner struct {
	stage *stopStage
	scans atomic.Int32
}

func (r *stopRunner) Prepare(ctx context.Context, w cloud.Worker, p backend.Preparation) (scan.Prepared, error) {
	if err := r.stage.wait(ctx, "preparing"); err != nil {
		return scan.Prepared{}, err
	}
	return (&runnerFixture{name: "masscan"}).Prepare(ctx, w, p)
}

func (r *stopRunner) Scan(ctx context.Context, _ cloud.Worker, _ backend.Plan, sink func(scan.Finding) error, _ func(scan.Progress)) error {
	r.scans.Add(1)
	if err := sink(scan.Finding{Address: netip.MustParseAddr("192.0.2.1"), Port: 80, Protocol: "tcp", State: "open", Timestamp: 1}); err != nil {
		return err
	}
	return r.stage.wait(ctx, "scanning")
}

func TestStopRunDuringExecution(t *testing.T) {
	for _, name := range []string{"accepted", "validating", "creating", "booting", "preparing", "scanning", "cleaning up"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			s := testStore(t)
			dc, err := s.WorkflowContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			m := NewManager(s, dc, t.TempDir())
			stage := &stopStage{name: name, entered: make(chan struct{}), release: make(chan struct{})}
			release := func() {
				select {
				case <-stage.release:
				default:
					close(stage.release)
				}
			}
			provider := &providerFixture{
				validate: func(ctx context.Context) error { return stage.wait(ctx, "validating") },
				workers: map[string]cloud.Worker{
					"unrelated": {ID: "unrelated", Label: cloud.Label, Tags: []string{"masscanr-run-another"}},
				},
			}
			runner := &stopRunner{stage: stage}
			m.Factory = func(r Run) *controller.Controller {
				b, _ := registry.Resolve("masscan")
				timeouts := r.Plan.Timeouts
				timeouts.Poll = time.Millisecond
				return &controller.Controller{RunID: r.ID, Backend: b, Provider: stopProvider{provider, stage}, Runner: runner, Timeouts: timeouts}
			}
			api := &API{Store: s}
			api.Extra = func(app *fiber.App) { m.Routes(api, app) }
			app := api.Handler()
			if err = dbos.Launch(dc); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { dbos.Shutdown(dc, 5*time.Second) })
			t.Cleanup(release)

			run := reserveFixture(t, s, "masscan")
			launch := func() {
				t.Helper()
				if err := m.Launch(run.ID); err != nil {
					t.Fatal(err)
				}
			}
			if name != "accepted" {
				launch()
				select {
				case <-stage.entered:
				case <-time.After(5 * time.Second):
					t.Fatalf("run did not reach %s", name)
				}
			}
			for range 2 {
				response := request(app, "POST", "/v1/runs/"+run.ID+"/stop", "")
				var snapshot Run
				if err := decodeTestResource(response.Body.Bytes(), &snapshot); response.Code != 202 || err != nil ||
					snapshot.ID != run.ID || !snapshot.StopRequested {
					t.Fatalf("stop response: %d %s (%v)", response.Code, response.Body, err)
				}
				if (name == "accepted" || name == "creating" || name == "cleaning up") && !snapshot.Active {
					t.Fatalf("stop settled before outstanding work finished: %+v", snapshot)
				}
			}
			if name == "accepted" {
				launch()
			}
			if name == "creating" || name == "cleaning up" {
				release()
			}

			settled := waitRun(t, s, run.ID)
			wantOutcome := "cancelled"
			if name == "cleaning up" {
				wantOutcome = "complete"
			}
			if !settled.Settled || settled.Summary.ScanOutcome != wantOutcome || settled.Summary.CleanupOutcome != "complete" {
				t.Fatalf("settled=%t phase=%s summary=%+v", settled.Settled, settled.Phase, settled.Summary)
			}
			wantCreates, wantScans := 1, int32(0)
			if name == "accepted" || name == "validating" {
				wantCreates = 0
			}
			if name == "scanning" || name == "cleaning up" {
				wantScans = 1
			}
			provider.mu.Lock()
			creates, remaining := provider.creates, len(provider.workers)
			_, unrelated := provider.workers["unrelated"]
			provider.mu.Unlock()
			if creates != wantCreates || runner.scans.Load() != wantScans || remaining != 1 || !unrelated {
				t.Fatalf("creates=%d scans=%d remaining=%d unrelated=%t", creates, runner.scans.Load(), remaining, unrelated)
			}
			if name == "scanning" {
				coverage, err := s.GetResultCoverage(ctx, run.ID)
				if err != nil || coverage.State != "partial" {
					t.Fatalf("cancelled coverage: %+v (%v)", coverage, err)
				}
				findings, err := s.ListScanResults(ctx, ResultFilter{RunID: run.ID, Limit: 10})
				if err != nil || len(findings) != 1 {
					t.Fatalf("cancelled findings: %+v (%v)", findings, err)
				}
			}
		})
	}
}

func TestDurableStopRejectsShardAdmission(t *testing.T) {
	ctx := t.Context()
	for _, stage := range []string{"initialization", "attempt"} {
		t.Run(stage, func(t *testing.T) {
			initialized := stage == "attempt"
			s := testStore(t)
			run := reserveFixture(t, s, "masscan")
			manifest, err := scan.Partition(run.Plan.Config.Targets, len(run.Plan.Config.Ports))
			if err != nil {
				t.Fatal(err)
			}
			var epoch int64
			if initialized {
				_, epoch, err = s.InitShardRun(ctx, run.ID, manifest, 1)
				if err != nil {
					t.Fatal(err)
				}
				if err = s.RecordShardWorker(ctx, run.ID, epoch, 1, "fixture-worker", "", "ready"); err != nil {
					t.Fatal(err)
				}
			}
			m := &Manager{Store: s}
			if err = m.requestStop(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
			if initialized {
				_, _, err = s.BeginShardAttempt(ctx, run.ID, epoch, 1, "fixture-worker")
			} else {
				_, _, err = s.InitShardRun(ctx, run.ID, manifest, 1)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("durable stop must cancel admission, got %v", err)
			}

			if !initialized {
				b, _ := registry.Resolve("masscan")
				c := controller.Controller{RunID: run.ID, Backend: b, ShardStore: s,
					Provider: &providerFixture{}, Runner: &runnerFixture{}, Timeouts: run.Plan.Timeouts}
				var journal bytes.Buffer
				summary, err := c.RunSharded(ctx, run.Plan.Config, &journal, nil, scanfile.State{})
				state, replayErr := scanfile.Replay(&journal, nil)
				if !errors.Is(err, context.Canceled) || summary.ScanOutcome != "cancelled" ||
					replayErr != nil || state.Finished == nil || state.Finished.ScanOutcome != "cancelled" {
					t.Fatalf("stopped initialization: summary=%+v run=%v replay=%v", summary, err, replayErr)
				}
			}
		})
	}
}

func TestBrowserStopRequiresSameOrigin(t *testing.T) {
	s := testStore(t)
	run := reserveFixture(t, s, "masscan")
	const origin = "https://scanner.internal"
	api := &API{Store: s, BrowserOrigins: []string{origin}}
	manager := &Manager{Store: s}
	api.Extra = func(app *fiber.App) { manager.Routes(api, app) }
	app := api.Handler()

	for _, check := range []struct {
		origin, site string
		status       int
	}{
		{"https://other.internal", "cross-site", 403},
		{origin, "same-origin", 202},
	} {
		req := httptest.NewRequest("POST", origin+"/v1/runs/"+run.ID+"/stop", nil)
		req.Header.Set("Origin", check.origin)
		req.Header.Set("Sec-Fetch-Site", check.site)
		req.Header.Set("Accept", jsonAPIMediaType)
		response, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		current, err := s.GetRun(t.Context(), run.ID)
		if response.StatusCode != check.status || err != nil || current.StopRequested != (check.status == 202) {
			t.Fatalf("browser %s: status=%d stop_requested=%t err=%v", check.site, response.StatusCode, current.StopRequested, err)
		}
	}
}
