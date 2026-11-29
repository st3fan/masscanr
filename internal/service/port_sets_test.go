package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/st3fan/masscanr/internal/scan"
)

func portSetTestApp(store *Store) *fiber.App {
	api := &API{Store: store, Resolve: func(_ context.Context, targets []scan.Target) ([]scan.Target, error) {
		return targets, nil
	}}
	api.Extra = func(app *fiber.App) { (&Manager{Store: store}).Routes(api, app) }
	return api.Handler()
}

func portSetPreflight(t *testing.T, app *fiber.App, id string) Plan {
	t.Helper()
	res := request(app, "POST", "/v1/scan-plans/"+id+"/preflight", "")
	var plan Plan
	if err := decodeTestResource(res.Body.Bytes(), &plan); res.Code != 201 || err != nil {
		t.Fatalf("preflight status %d: %s (%v)", res.Code, res.Body, err)
	}
	return plan
}

func TestSharedPortSetAndRepeatExecution(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	app := portSetTestApp(store)
	target, err := store.CreateTarget(ctx, "Fixture network", []string{"192.0.2.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	created := request(app, "POST", portSetsPath, `{"data":{"type":"port-sets","attributes":{"name":" Web ","ports":"443,80-81,80"}}}`)
	var set PortSet
	if err = decodeTestResource(created.Body.Bytes(), &set); created.Code != 201 || err != nil || set.Name != "Web" || set.Ports != "80-81,443" {
		t.Fatalf("create Port Set: %d %s (%v)", created.Code, created.Body, err)
	}
	createPlan := func(name string) ScanPlan {
		t.Helper()
		body := fmt.Sprintf(`{"data":{"type":"scan-plans","attributes":{"name":%q,"target_id":%q,"port_set_id":%q}}}`, name, target.ID, set.ID)
		res := request(app, "POST", "/v1/scan-plans", body)
		var plan ScanPlan
		if err := decodeTestResource(res.Body.Bytes(), &plan); res.Code != 201 || err != nil ||
			plan.PortSetID != set.ID || plan.Settings.Ports != set.Ports {
			t.Fatalf("create plan: %d %s (%v)", res.Code, res.Body, err)
		}
		return plan
	}
	first, second := createPlan("Daily"), createPlan("Weekly")
	runs, err := store.ListRuns(ctx, RunFilter{Limit: 10})
	if err != nil || len(runs) != 0 {
		t.Fatalf("saving plans created runs: %v, %v", runs, err)
	}

	preflight := portSetPreflight(t, app, first.ID)
	if preflight.PortSetID != set.ID || preflight.PortSetRevision != 1 || preflight.Config.PortSpec() != "80-81,443" {
		t.Fatalf("initial preflight: %+v", preflight)
	}
	run, err := store.ReserveScanPlan(ctx, first.ID, preflight.ID, "first", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `UPDATE masscanr.runs SET active=false WHERE id=$1`, run.ID); err != nil {
		t.Fatal(err)
	}
	stale := portSetPreflight(t, app, second.ID)
	edit := fmt.Sprintf(`{"data":{"type":"port-sets","id":%q,"attributes":{"revision":1,"ports":"8443"}}}`, set.ID)
	if res := request(app, "PATCH", portSetsPath+"/"+set.ID, edit); res.Code != 200 {
		t.Fatalf("edit Port Set: %d %s", res.Code, res.Body)
	}
	if _, err := store.ReserveScanPlan(ctx, second.ID, stale.ID, "stale", true); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed Port Set should invalidate preflight: %v", err)
	}
	retry, err := store.ReserveScanPlan(ctx, first.ID, preflight.ID, "first", true)
	if err != nil || retry.ID != run.ID || retry.Plan.Config.PortSpec() != "80-81,443" {
		t.Fatalf("accepted run changed: %+v (%v)", retry, err)
	}
	fresh := portSetPreflight(t, app, first.ID)
	if fresh.PortSetRevision != 2 || fresh.Config.PortSpec() != "8443" {
		t.Fatalf("fresh preflight: %+v", fresh)
	}
	rerun, err := store.ReserveScanPlan(ctx, first.ID, fresh.ID, "second", true)
	if err != nil || rerun.ID == run.ID {
		t.Fatalf("repeat execution: %+v (%v)", rerun, err)
	}

	mutation := fmt.Sprintf(`{"data":{"type":"scan-plans","id":%q,"attributes":{"revision":1,"settings":{"ports":"22"}}}}`, second.ID)
	patched := request(app, "PATCH", "/v1/scan-plans/"+second.ID, mutation)
	var legacy ScanPlan
	if err = decodeTestResource(patched.Body.Bytes(), &legacy); patched.Code != 200 || err != nil || legacy.PortSetID == set.ID || legacy.Settings.Ports != "22" {
		t.Fatalf("legacy edit: %d %s (%v)", patched.Code, patched.Body, err)
	}
	current, err := store.GetScanPlan(ctx, first.ID)
	if err != nil || current.Settings.Ports != "8443" || current.ArchivedAt != nil || current.Revision != 1 {
		t.Fatalf("shared plan was changed by legacy edit: %+v (%v)", current, err)
	}

	stale = portSetPreflight(t, app, first.ID)
	archive := fmt.Sprintf(`{"data":{"type":"port-sets","id":%q,"attributes":{"revision":2,"archived":true}}}`, set.ID)
	if res := request(app, "PATCH", portSetsPath+"/"+set.ID, archive); res.Code != 200 {
		t.Fatalf("archive Port Set: %d %s", res.Code, res.Body)
	}
	if _, err = store.ReserveScanPlan(ctx, first.ID, stale.ID, "archived", true); !errors.Is(err, ErrConflict) {
		t.Fatalf("archived Port Set should invalidate preflight: %v", err)
	}
	if res := request(app, "POST", "/v1/scan-plans/"+first.ID+"/preflight", ""); res.Code != 409 {
		t.Fatalf("archived Port Set allowed new preflight: %d %s", res.Code, res.Body)
	}
}

func TestVersion9PortSetMigrationPreservesPlanScopesAndRuns(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	target, err := store.CreateTarget(ctx, "Fixture network", []string{"192.0.2.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	settings := DefaultScanPlanSettings()
	settings.Ports = "80,443,8000-8002"
	active, err := store.CreateScanPlan(ctx, "Legacy plan", target.ID, settings)
	if err != nil {
		t.Fatal(err)
	}
	historical, err := store.CreateScanPlan(ctx, "Legacy plan", target.ID, settings)
	if err != nil {
		t.Fatal(err)
	}
	preflight := portSetPreflight(t, portSetTestApp(store), historical.ID)
	run, err := store.ReserveScanPlan(ctx, historical.ID, preflight.ID, "legacy", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.ArchiveScanPlan(ctx, historical.ID, historical.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `
DROP TABLE masscanr.scan_plan_port_sets;
DROP TABLE masscanr.port_sets;
UPDATE masscanr.version SET version=9;
UPDATE masscanr.runs
SET active=false,data=data #- '{preflight,port_set_id}' #- '{preflight,port_set_revision}' #- '{preflight,port_set_name}' #- '{preflight,port_sets}';`); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(ctx, store.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Pool.Close()
	migrated, err := reopened.GetScanPlan(ctx, active.ID)
	if err != nil || migrated.PortSetID == "" || migrated.Settings.Ports != settings.Ports || migrated.ArchivedAt != nil {
		t.Fatalf("active plan migration: %+v (%v)", migrated, err)
	}
	archived, err := reopened.GetScanPlan(ctx, historical.ID)
	if err != nil || archived.PortSetID == "" || archived.PortSetID == migrated.PortSetID ||
		archived.Settings.Ports != settings.Ports || archived.ArchivedAt == nil {
		t.Fatalf("archived plan migration: %+v (%v)", archived, err)
	}
	saved, err := reopened.GetRun(ctx, run.ID)
	if err != nil || saved.Active || saved.ScanPlanID != historical.ID || saved.Plan.PortSetID != "" || saved.Plan.Config.PortSpec() != settings.Ports {
		t.Fatalf("historical run migration: %+v (%v)", saved, err)
	}
}

func TestScanPlanUnionsSelectedPortSets(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	app := portSetTestApp(store)
	target, err := store.CreateTarget(ctx, "Fixture network", []string{"192.0.2.1"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.CreatePortSet(ctx, "First", "80-85,443")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.CreatePortSet(ctx, "Second", "84-90,443")
	if err != nil {
		t.Fatal(err)
	}
	third, err := store.CreatePortSet(ctx, "Third", "0,65535")
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"data":{"type":"scan-plans","attributes":{"name":"Union fixture","target_id":%q,"port_set_ids":[%q,%q,%q]}}}`, target.ID, third.ID, first.ID, second.ID)
	response := request(app, "POST", "/v1/scan-plans", body)
	var plan ScanPlan
	const union = "0,80-90,443,65535"
	ids := []string{first.ID, second.ID, third.ID}
	slices.Sort(ids)
	if err := decodeTestResource(response.Body.Bytes(), &plan); response.Code != 201 || err != nil ||
		plan.PortSetID != "" || !slices.Equal(plan.PortSetIDs, ids) || plan.Settings.Ports != union {
		t.Fatalf("create plan with multiple sets: %d %s (%v)", response.Code, response.Body, err)
	}
	path := "/v1/scan-plans/" + plan.ID
	patch := func(attributes string, status int) {
		t.Helper()
		body := fmt.Sprintf(`{"data":{"type":"scan-plans","id":%q,"attributes":%s}}`, plan.ID, attributes)
		res := request(app, "PATCH", path, body)
		if res.Code != status {
			t.Fatalf("patch returned %d, want %d: %s", res.Code, status, res.Body)
		}
	}
	patch(`{"revision":1,"port_set_ids":[]}`, 400)
	patch(fmt.Sprintf(`{"revision":1,"port_set_ids":[%q,%q]}`, first.ID, first.ID), 400)
	patch(fmt.Sprintf(`{"revision":1,"port_set_id":%q}`, first.ID), 409)
	patch(`{"revision":1,"settings":{"ports":"22"}}`, 409)
	patch(fmt.Sprintf(`{"revision":1,"port_set_ids":[%q,%q,%q]}`, second.ID, first.ID, third.ID), 200)

	before := portSetPreflight(t, app, plan.ID)
	if before.Config.PortSpec() != union || len(before.PortSets) != 3 {
		t.Fatalf("preflight scope: %+v", before)
	}
	for i, set := range before.PortSets {
		if set.ID != ids[i] || set.Name == "" || set.Revision != 1 {
			t.Fatalf("preflight set: %+v", set)
		}
	}

	name := "Renamed second set"
	if _, err := store.UpdatePortSet(ctx, second.ID, PortSetPatch{Revision: second.Revision, Name: &name}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReserveScanPlan(ctx, plan.ID, before.ID, "stale-set", true); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected conflict after edit with identical union: %v", err)
	}
	before = portSetPreflight(t, app, plan.ID)
	archived := true
	if _, err := store.UpdatePortSet(ctx, third.ID, PortSetPatch{Revision: third.Revision, Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReserveScanPlan(ctx, plan.ID, before.ID, "archived-set", true); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected conflict after archive: %v", err)
	}
	if res := request(app, "POST", path+"/preflight", ""); res.Code != 409 {
		t.Fatalf("archived selection allowed preflight: %d %s", res.Code, res.Body)
	}
	patch(fmt.Sprintf(`{"revision":2,"port_set_ids":[%q,%q]}`, first.ID, second.ID), 200)
	after := portSetPreflight(t, app, plan.ID)
	if after.Config.PortSpec() != "80-90,443" || len(after.PortSets) != 2 {
		t.Fatalf("updated preflight: %+v", after)
	}
}

func TestVersion10MigratesSinglePortSetSelection(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	target, err := store.CreateTarget(ctx, "Fixture network", []string{"192.0.2.1"})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := store.CreateScanPlan(ctx, "Single set", target.ID, DefaultScanPlanSettings())
	if err != nil {
		t.Fatal(err)
	}
	before := portSetPreflight(t, portSetTestApp(store), plan.ID)
	if _, err := store.Pool.Exec(ctx, `
ALTER TABLE masscanr.scan_plans ADD COLUMN port_set_id text REFERENCES masscanr.port_sets(id);
UPDATE masscanr.scan_plans p SET port_set_id=l.port_set_id FROM masscanr.scan_plan_port_sets l WHERE l.scan_plan_id=p.id;
ALTER TABLE masscanr.scan_plans ALTER COLUMN port_set_id SET NOT NULL;
DROP TABLE masscanr.scan_plan_port_sets;
UPDATE masscanr.scan_preflights SET data=data - 'port_sets';
UPDATE masscanr.version SET version=10;`); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, store.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Pool.Close()
	got, err := reopened.GetScanPlan(ctx, plan.ID)
	if err != nil || got.PortSetID != plan.PortSetID || !slices.Equal(got.PortSetIDs, []string{plan.PortSetID}) || got.Settings.Ports != plan.Settings.Ports {
		t.Fatalf("migrated plan: %+v (%v)", got, err)
	}
	if _, err = reopened.ReserveScanPlan(ctx, plan.ID, before.ID, "existing-review", true); err != nil {
		t.Fatalf("migrated single-set preflight: %v", err)
	}
}
