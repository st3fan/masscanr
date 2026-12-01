package service

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/st3fan/masscanr/internal/backend"
	"github.com/st3fan/masscanr/internal/backend/registry"
	"github.com/st3fan/masscanr/internal/cloud"
	"github.com/st3fan/masscanr/internal/controller"
	"github.com/st3fan/masscanr/internal/scan"
	"github.com/st3fan/masscanr/internal/scanfile"
)

type bannerRunnerFixture struct {
	runnerFixture
	started      chan []netip.AddrPort
	stop         bool
	unidentified bool
}

func (r *bannerRunnerFixture) Scan(_ context.Context, _ cloud.Worker, _ backend.Plan, sink func(scan.Finding) error, _ func(scan.Progress)) error {
	finding := scan.Finding{Address: netip.MustParseAddr("192.0.2.1"), Port: 8443, Protocol: "tcp", State: "open", Timestamp: 1}
	// Repeat the observation. Enrichment should still claim the endpoint once.
	return errors.Join(sink(finding), sink(finding))
}

func (r *bannerRunnerFixture) DiscoverBanners(ctx context.Context, _ cloud.Worker, endpoints []netip.AddrPort) (map[netip.AddrPort][]scan.BannerEvidence, error) {
	r.started <- slices.Clone(endpoints)
	if r.unidentified {
		return nil, nil
	}
	result := map[netip.AddrPort][]scan.BannerEvidence{
		netip.MustParseAddrPort("192.0.2.1:8443"): {{Protocol: "https", Tool: "httpx fixture", StatusCode: 200, Title: "Fixture site"}},
	}
	if r.stop {
		<-ctx.Done()
		return result, ctx.Err()
	}
	return result, nil
}

func TestBannerDiscoveryAcrossRunAndReplay(t *testing.T) {
	for _, scenario := range []struct {
		name, state string
		stop        bool
	}{
		{name: "complete", state: "identified"},
		{name: "unidentified", state: "unidentified"},
		{name: "stop during discovery", state: "incomplete", stop: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := t.Context()
			store := testStore(t)
			target, err := store.CreateTarget(ctx, "Banner fixture", []string{"192.0.2.1"})
			if err != nil {
				t.Fatal(err)
			}
			settings := DefaultScanPlanSettings()
			settings.Ports = "443,8443"
			plan, err := store.CreateScanPlan(ctx, "Banner plan", target.ID, settings)
			if err != nil {
				t.Fatal(err)
			}
			app := portSetTestApp(store)
			old := portSetPreflight(t, app, plan.ID)
			if old.Config.BannerEndpointLimit != 0 {
				t.Fatal("legacy plans should be opt-in")
			}
			path := "/v1/scan-plans/" + plan.ID
			update := fmt.Sprintf(`{"data":{"type":"scan-plans","id":%q,"attributes":{"revision":1,"settings":{"banner_discovery":true}}}}`, plan.ID)
			saved := request(app, "PATCH", path, update)
			if saved.Code != 200 || decodeTestResource(saved.Body.Bytes(), &plan) != nil || !plan.Settings.BannerDiscovery {
				t.Fatalf("enable discovery: %d %s", saved.Code, saved.Body)
			}
			preflight := portSetPreflight(t, app, plan.ID)
			if preflight.Config.BannerEndpointLimit != scan.MaxBannerEndpoints || !preflight.RequiresConfirmation {
				t.Fatal("preflight did not freeze the discovery budget")
			}
			if _, err := store.ReserveScanPlan(ctx, plan.ID, preflight.ID, newID(), false); !errors.Is(err, ErrConflict) {
				t.Fatalf("start without confirmation: %v", err)
			}
			run, err := store.ReserveScanPlan(ctx, plan.ID, preflight.ID, newID(), true)
			if err != nil {
				t.Fatal(err)
			}
			dc, err := store.WorkflowContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			manager := NewManager(store, dc, t.TempDir())
			provider := &providerFixture{workers: map[string]cloud.Worker{}}
			runner := &bannerRunnerFixture{runnerFixture: runnerFixture{name: "masscan"}, started: make(chan []netip.AddrPort, 1), stop: scenario.stop, unidentified: scenario.state == "unidentified"}
			manager.Factory = func(run Run) *controller.Controller {
				scanner, _ := registry.Resolve("masscan")
				timeouts := run.Plan.Timeouts
				timeouts.Poll = time.Millisecond
				return &controller.Controller{RunID: run.ID, Backend: scanner, Provider: provider, Runner: runner, Timeouts: timeouts}
			}
			if err = dbos.Launch(dc); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { dbos.Shutdown(dc, 5*time.Second) })
			if err = manager.Launch(run.ID); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-runner.started:
				want := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:8443")}
				if !slices.Equal(got, want) {
					t.Fatalf("discovery inputs = %v, want %v", got, want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("discovery never started")
			}
			if scenario.stop {
				if err := manager.requestStop(ctx, run.ID); err != nil {
					t.Fatal(err)
				}
			}
			finished := waitRun(t, store, run.ID)
			if finished.Summary.ScanOutcome != "complete" || finished.Summary.CleanupOutcome != "complete" {
				t.Fatalf("unexpected scan or cleanup outcome: %+v", finished.Summary)
			}
			if err := store.RebuildRunResults(ctx, run.ID, finished.Artifact); err != nil {
				t.Fatal(err)
			}
			response := request(app, "GET", "/v1/scan-results?filter[run_id]="+run.ID, "")
			var results []ScanResult
			if response.Code != 200 || decodeTestList(response.Body.Bytes(), &results) != nil || len(results) != 1 {
				t.Fatalf("results response: %d %s", response.Code, response.Body)
			}
			result := results[0]
			discovery := result.BannerDiscovery
			if result.Observations != 2 || result.Coverage != "complete" || discovery == nil ||
				discovery.State != scenario.state || discovery.ObservedAt.IsZero() {
				t.Fatalf("replayed result: %+v discovery=%+v", result, discovery)
			}
			if scenario.state == "unidentified" {
				if len(discovery.Evidence) != 0 {
					t.Fatalf("unexpected evidence: %+v", discovery.Evidence)
				}
			} else if len(discovery.Evidence) != 1 || discovery.Evidence[0].Title != "Fixture site" {
				t.Fatalf("lost evidence: %+v", discovery.Evidence)
			}
		})
	}
}

func TestBannerClaimsApplyFrozenBudgetAndObservedScope(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	target, err := store.CreateTarget(ctx, "Budget fixture", []string{"192.0.2.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	settings := DefaultScanPlanSettings()
	settings.Ports, settings.BannerDiscovery = "80", true
	plan, err := store.CreateScanPlan(ctx, "Budget plan", target.ID, settings)
	if err != nil {
		t.Fatal(err)
	}
	preflight := portSetPreflight(t, portSetTestApp(store), plan.ID)
	run, err := store.ReserveScanPlan(ctx, plan.ID, preflight.ID, newID(), true)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := scan.Partition(run.Plan.Config.Targets, len(run.Plan.Config.Ports))
	if err != nil {
		t.Fatal(err)
	}
	_, epoch, err := store.InitShardRun(ctx, run.ID, manifest, 1)
	if err != nil {
		t.Fatal(err)
	}
	sink := store.ResultSink(run.ID, run.TargetID)
	findings := make([]scanfile.Finding, 0, scan.MaxBannerEndpoints+1)
	endpoints := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:443")}
	for i := range scan.MaxBannerEndpoints + 1 {
		ip := netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 1)})
		findings = append(findings, scanfile.Finding{
			IP: ip, Port: 80, Protocol: "tcp", State: "open", Target: "192.0.2.0/24",
		})
		endpoints = append(endpoints, netip.AddrPortFrom(ip, 80))
	}
	if err = sink.WriteBatch(ctx, 1, findings); err != nil {
		t.Fatal(err)
	}
	if _, _, err = sink.ClaimBanners(ctx, epoch, 1, endpoints); !errors.Is(err, ErrConflict) {
		t.Fatalf("mismatched frozen budget was accepted: %v", err)
	}
	first, full, err := sink.ClaimBanners(ctx, epoch, scan.MaxBannerEndpoints, endpoints[:2])
	if err != nil || full || len(first) != 1 || first[0] != endpoints[1] {
		t.Fatalf("claimed an unobserved endpoint: %v full=%t err=%v", first, full, err)
	}
	rest, full, err := sink.ClaimBanners(ctx, epoch, scan.MaxBannerEndpoints, endpoints[1:])
	if err != nil || !full || !slices.Equal(rest, endpoints[2:scan.MaxBannerEndpoints+1]) {
		t.Fatalf("unexpected claim after duplicate and exhaustion: %d full=%t err=%v", len(rest), full, err)
	}
}
