package service

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
)

func TestDevelopmentSeed(t *testing.T) {
	ctx := t.Context()
	url := testDatabaseURL(t)
	store, err := openStore(ctx, url, true)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Pool.Close()

	api := &API{Store: store}
	manager := &Manager{Store: store}
	api.Extra = func(app *fiber.App) { manager.Routes(api, app) }
	app := api.Handler()
	response := request(app, "GET", "/v1/targets", "")
	var targets []Target
	if err = decodeTestList(response.Body.Bytes(), &targets); response.Code != http.StatusOK || err != nil || len(targets) != 3 {
		t.Fatalf("targets response: %d %s (%v)", response.Code, response.Body, err)
	}
	wants := map[string]struct {
		cidrs []string
		plan  string
		ports string
	}{
		"Home": {[]string{"192.168.0.0/16"}, "Home Databases", "1433,1521,3306,5432,5984,6379,9042,9200,27017"},
		"PepsiCo": {[]string{
			"204.136.98.0/23", "204.136.96.0/23", "204.136.79.0/24", "204.136.78.0/24", "204.136.77.0/24",
			"204.136.76.0/24", "204.136.75.0/24", "204.136.74.0/24", "204.136.72.0/23",
		}, "PepsiCo Web and Databases", "80,443,1433,1521,3306,5432,5984,6379,9042,9200,27017"},
		"Bell": {[]string{"184.150.208.0/21"}, "Bell SSH", "22"},
	}
	targetByID := make(map[string]Target)
	for _, target := range targets {
		if target.ArchivedAt == nil || !slices.Equal(target.Inputs(), wants[target.Name].cidrs) {
			t.Fatalf("unexpected fixture Target %+v", target)
		}
		if _, err = store.CreateScanPlan(ctx, "Attempt to reuse fixture", target.ID, DefaultScanPlanSettings()); !errors.Is(err, ErrConflict) {
			t.Fatalf("expected archived Target to reject new plans, got %v", err)
		}
		targetByID[target.ID] = target
	}

	sets, err := store.ListPortSets(ctx, "", 10)
	if err != nil || len(sets) != 3 {
		t.Fatalf("expected three Port Sets: %+v (%v)", sets, err)
	}
	setNames := make(map[string]string)
	for _, set := range sets {
		setNames[set.ID] = set.Name
	}

	response = request(app, "GET", "/v1/scan-plans", "")
	var plans []ScanPlan
	if err = decodeTestList(response.Body.Bytes(), &plans); response.Code != http.StatusOK || err != nil || len(plans) != 3 {
		t.Fatalf("plans response: %d %s (%v)", response.Code, response.Body, err)
	}
	for _, plan := range plans {
		want := wants[targetByID[plan.TargetID].Name]
		if plan.ArchivedAt != nil || plan.Name != want.plan || plan.Settings.Ports != want.ports {
			t.Fatalf("unexpected fixture ScanPlan %+v", plan)
		}
		if targetByID[plan.TargetID].Name == "PepsiCo" {
			var names []string
			for _, id := range plan.PortSetIDs {
				names = append(names, setNames[id])
			}
			slices.Sort(names)
			if !slices.Equal(names, []string{"Databases", "Web"}) {
				t.Fatalf("expected separate Web and Databases sets, got %v", names)
			}
		}
		path := "/v1/scan-plans/" + plan.ID
		edit := fmt.Sprintf(`{"data":{"type":"scan-plans","id":%q,"attributes":{"revision":1,"name":%q}}}`, plan.ID, plan.Name+" revised")
		saved := request(app, "PATCH", path, edit)
		var updated ScanPlan
		if err := decodeTestResource(saved.Body.Bytes(), &updated); saved.Code != http.StatusOK || err != nil ||
			updated.TargetID != plan.TargetID || updated.Revision != 2 || updated.ArchivedAt != nil {
			t.Fatalf("fixture plan edit: %d %s (%v)", saved.Code, saved.Body, err)
		}
		for _, other := range targets {
			if other.ID != plan.TargetID {
				move := fmt.Sprintf(`{"data":{"type":"scan-plans","id":%q,"attributes":{"revision":2,"target_id":%q}}}`, plan.ID, other.ID)
				if response := request(app, "PATCH", path, move); response.Code != http.StatusConflict {
					t.Fatalf("fixture plan selected a different archived Target: %d %s", response.Code, response.Body)
				}
				break
			}
		}
		preflight := request(app, "POST", path+"/preflight", "")
		if preflight.Code != http.StatusConflict {
			t.Fatalf("fixture preflight returned %d: %s", preflight.Code, preflight.Body)
		}
	}

	response = request(app, "GET", "/v1/runs", "")
	var runs []Run
	if err = decodeTestList(response.Body.Bytes(), &runs); response.Code != http.StatusOK || err != nil || len(runs) != 2 {
		t.Fatalf("runs response: %d %s (%v)", response.Code, response.Body, err)
	}
	if runs[0].Phase != "failed" || runs[1].Phase != "completed" || runs[1].Summary.Found != 3 {
		t.Fatalf("unexpected sample runs: %+v", runs)
	}
	for _, run := range runs {
		if run.Active || !run.Settled || !run.Sample || targetByID[run.TargetID].Name != "Home" {
			t.Fatalf("unexpected sample run state: %+v", run)
		}
		body := fmt.Sprintf(`{"data":{"type":"runs","attributes":{"preflight_id":"%s","confirm":true}}}`, run.Plan.ID)
		req := httptest.NewRequest(http.MethodPost, "/v1/scan-plans/"+run.ScanPlanID+"/start", strings.NewReader(body))
		req.Header.Set("Content-Type", jsonAPIMediaType)
		req.Header.Set("Idempotency-Key", "fixture-must-stay-settled")
		start, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		start.Body.Close()
		if start.StatusCode != http.StatusNotFound {
			t.Fatalf("fixture start returned %d", start.StatusCode)
		}
	}
	active, err := store.ActiveRuns(ctx)
	if err != nil || len(active) != 0 {
		t.Fatalf("unexpected active runs: %v, %v", active, err)
	}
	var workerHistory []RunWorker
	response = request(app, "GET", "/v1/runs/"+runs[1].ID+"/workers", "")
	if err = decodeTestList(response.Body.Bytes(), &workerHistory); err != nil || response.Code != http.StatusOK ||
		len(workerHistory) != 2 || workerHistory[0].IP != "192.0.2.41" || workerHistory[1].IP != "192.0.2.42" ||
		workerHistory[0].Slot != workerHistory[1].Slot || workerHistory[0].Cleanup != "complete" {
		t.Fatalf("sample replacement history: %d %s (%v)", response.Code, response.Body, err)
	}
	workerHistory = nil
	response = request(app, "GET", "/v1/runs/"+runs[0].ID+"/workers", "")
	if err = decodeTestList(response.Body.Bytes(), &workerHistory); err != nil || response.Code != http.StatusOK ||
		len(workerHistory) != 1 || workerHistory[0].IP != "" {
		t.Fatalf("sample missing IP: %d %s (%v)", response.Code, response.Body, err)
	}
	var results []ScanResult
	response = request(app, "GET", "/v1/scan-results", "")
	if err = decodeTestList(response.Body.Bytes(), &results); err != nil || response.Code != http.StatusOK || len(results) != 3 {
		t.Fatalf("sample results: %d %s (%v)", response.Code, response.Body, err)
	}
	for _, result := range results {
		if !result.Sample || result.RunID != runs[1].ID || result.TargetID != runs[1].TargetID {
			t.Fatalf("sample finding provenance: %+v", result)
		}
	}
	checkDevelopmentSeedState(t, url, true, 3, 3, 2)
}

func TestDevelopmentSeedLeavesInitializedDatabaseAlone(t *testing.T) {
	url := testDatabaseURL(t)
	checkDevelopmentSeedState(t, url, false, 0, 0, 0)
	checkDevelopmentSeedState(t, url, true, 0, 0, 0)

	store, err := Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Pool.Close()
	target, err := store.CreateTarget(t.Context(), "Home", []string{"192.0.2.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	checkDevelopmentSeedState(t, url, true, 1, 0, 0)
	after, err := store.GetTargetByName(t.Context(), "Home")
	if err != nil || after.ID != target.ID || after.ArchivedAt != nil || !slices.Equal(after.Inputs(), target.Inputs()) {
		t.Fatalf("existing Target changed: %+v (%v)", after, err)
	}
}

func checkDevelopmentSeedState(t *testing.T, url string, enabled bool, wantTargets, wantPlans, wantRuns int) {
	t.Helper()
	store, err := openStore(t.Context(), url, enabled)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Pool.Close()
	var targets, plans, runs int
	err = store.Pool.QueryRow(t.Context(), `SELECT
    (SELECT count(*) FROM masscanr.targets),
    (SELECT count(*) FROM masscanr.scan_plans),
    (SELECT count(*) FROM masscanr.runs)`).Scan(&targets, &plans, &runs)
	if err != nil || targets != wantTargets || plans != wantPlans || runs != wantRuns {
		t.Fatalf("development=%t targets=%d plans=%d runs=%d (%v)", enabled, targets, plans, runs, err)
	}
}
