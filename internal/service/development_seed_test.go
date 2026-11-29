package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
)

func TestDevelopmentSeed(t *testing.T) {
	ctx := t.Context()
	url := testDatabaseURL(t)
	store, err := openStore(ctx, url, true)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Pool.Close()

	app := portSetTestApp(store)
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
		if target.ArchivedAt != nil || !slices.Equal(target.Inputs(), wants[target.Name].cidrs) {
			t.Fatalf("unexpected fixture Target %+v", target)
		}
		path := "/v1/targets/" + target.ID
		entries, err := json.Marshal(target.Inputs())
		if err != nil {
			t.Fatal(err)
		}
		edit := fmt.Sprintf(`{"data":{"type":"targets","id":%q,"attributes":{"revision":1,"entries":%s}}}`, target.ID, entries)
		response := request(app, "PATCH", path, edit)
		var updated Target
		if err = decodeTestResource(response.Body.Bytes(), &updated); response.Code != http.StatusOK || err != nil ||
			updated.ArchivedAt != nil || updated.Revision != 2 {
			t.Fatalf("fixture Target edit: %d %s (%v)", response.Code, response.Body, err)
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
		preflight := portSetPreflight(t, app, plan.ID)
		if preflight.TargetID != plan.TargetID || preflight.TargetRevision != 2 {
			t.Fatalf("preflight did not use the updated fixture Target: %+v", preflight)
		}
	}

	reused, err := store.CreateScanPlan(ctx, "Reuse a seeded Target", targets[0].ID, DefaultScanPlanSettings())
	if err != nil || reused.TargetID != targets[0].ID || reused.ArchivedAt != nil {
		t.Fatalf("create plan with seeded Target: %+v (%v)", reused, err)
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

func TestVersion12TargetMigration(t *testing.T) {
	ctx := t.Context()
	url := testDatabaseURL(t)
	store, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Pool.Close()

	target, err := store.CreateTarget(ctx, "Formerly marked Target", []string{"192.0.2.10/32"})
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := store.CreateTarget(ctx, "Ordinary Target", []string{"192.0.2.20/32"})
	if err != nil {
		t.Fatal(err)
	}
	archive := true
	ordinary, err = store.UpdateTarget(ctx, ordinary.ID, ordinary.Revision, TargetPatch{Archived: &archive})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := store.CreateScanPlan(ctx, "Existing plan", target.ID, DefaultScanPlanSettings())
	if err != nil {
		t.Fatal(err)
	}

	if _, err = store.Pool.Exec(ctx, `
		ALTER TABLE masscanr.targets ADD COLUMN sample boolean NOT NULL DEFAULT false;
		UPDATE masscanr.version SET version=12;
	`); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Pool.Exec(ctx, `UPDATE masscanr.targets SET sample=true WHERE id=$1`, target.ID); err != nil {
		t.Fatal(err)
	}
	store.Pool.Close()

	reopened, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Pool.Close()
	var hasColumn bool
	err = reopened.Pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM information_schema.columns
		WHERE table_schema='masscanr' AND table_name='targets' AND column_name='sample'
	)`).Scan(&hasColumn)
	if err != nil || hasColumn {
		t.Fatalf("legacy Target column exists: %t (%v)", hasColumn, err)
	}

	app := portSetTestApp(reopened)
	for _, want := range []Target{target, ordinary} {
		got, err := reopened.GetTarget(ctx, want.ID)
		if err != nil || got.ID != want.ID || got.Name != want.Name || got.Revision != want.Revision ||
			!slices.Equal(got.Entries, want.Entries) || (got.ArchivedAt == nil) != (want.ArchivedAt == nil) {
			t.Fatalf("existing Target changed: got %+v, want %+v (%v)", got, want, err)
		}
		response := request(app, "GET", "/v1/targets/"+want.ID, "")
		var attributes map[string]json.RawMessage
		if err := decodeTestResource(response.Body.Bytes(), &attributes); response.Code != http.StatusOK || err != nil {
			t.Fatalf("get migrated Target: %d %s (%v)", response.Code, response.Body, err)
		}
		if _, exists := attributes["sample"]; exists {
			t.Fatalf("get migrated Target returned legacy attribute: %s", response.Body)
		}
	}

	preflight := portSetPreflight(t, app, plan.ID)
	run, err := reopened.ReserveScanPlan(ctx, plan.ID, preflight.ID, "migrated-target", true)
	if err != nil || run.TargetID != target.ID || run.ScanPlanID != plan.ID {
		t.Fatalf("reserve plan with migrated Target: %+v (%v)", run, err)
	}
}
