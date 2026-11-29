package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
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
		if target.ArchivedAt != nil || !target.Sample || !slices.Equal(target.Inputs(), wants[target.Name].cidrs) {
			t.Fatalf("unexpected fixture Target %+v", target)
		}
		path := "/v1/targets/" + target.ID
		clear := fmt.Sprintf(`{"data":{"type":"targets","id":%q,"attributes":{"revision":1,"sample":false}}}`, target.ID)
		if response := request(app, "PATCH", path, clear); response.Code != http.StatusBadRequest {
			t.Fatalf("sample marker was writable: %d %s", response.Code, response.Body)
		}
		entries, err := json.Marshal(target.Inputs())
		if err != nil {
			t.Fatal(err)
		}
		edit := fmt.Sprintf(`{"data":{"type":"targets","id":%q,"attributes":{"revision":1,"entries":%s}}}`, target.ID, entries)
		response := request(app, "PATCH", path, edit)
		var updated Target
		if err = decodeTestResource(response.Body.Bytes(), &updated); response.Code != http.StatusOK || err != nil ||
			updated.ArchivedAt != nil || !updated.Sample || updated.Revision != 2 {
			t.Fatalf("sample Target edit: %d %s (%v)", response.Code, response.Body, err)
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
		preflight := request(app, "POST", path+"/preflight", "")
		if preflight.Code != http.StatusConflict {
			t.Fatalf("fixture preflight returned %d: %s", preflight.Code, preflight.Body)
		}
	}

	reused, err := store.CreateScanPlan(ctx, "Reuse a sample Target", targets[0].ID, DefaultScanPlanSettings())
	if err != nil || reused.ArchivedAt != nil {
		t.Fatalf("create plan with sample Target: %+v (%v)", reused, err)
	}
	if response := request(app, "POST", "/v1/scan-plans/"+reused.ID+"/preflight", ""); response.Code != http.StatusConflict {
		t.Fatalf("new plan with sample Target passed preflight: %d %s", response.Code, response.Body)
	}

	for _, path := range []string{"/v1/runs", "/v1/scan-results", vmHistoryPath} {
		response := request(app, "GET", path, "")
		var records []json.RawMessage
		if err := decodeTestList(response.Body.Bytes(), &records); response.Code != http.StatusOK || err != nil || len(records) != 0 {
			t.Fatalf("expected empty history at %s: %d %s (%v)", path, response.Code, response.Body, err)
		}
	}
	checkDevelopmentSeedState(t, url, true, 3, 4, 0)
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

func TestSampleTargetCannotReserveLiveRun(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	target, err := store.CreateTarget(ctx, "Offline test target", []string{"192.0.2.10/32"})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := store.CreateScanPlan(ctx, "Offline test plan", target.ID, DefaultScanPlanSettings())
	if err != nil {
		t.Fatal(err)
	}
	preflight := portSetPreflight(t, portSetTestApp(store), plan.ID)
	if _, err := store.Pool.Exec(ctx, `UPDATE masscanr.targets SET sample=true WHERE id=$1`, target.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReserveScanPlan(ctx, plan.ID, preflight.ID, "sample-target", true); !errors.Is(err, ErrConflict) {
		t.Fatalf("sample Target allowed a live reservation: %v", err)
	}
}
