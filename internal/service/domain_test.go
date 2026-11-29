package service

import (
	"context"
	"testing"
	"time"
)

func TestNormalizeTargetEntries(t *testing.T) {
	entries, err := NormalizeTargetEntries([]string{"192.0.2.1", "198.51.100.42/24", "as03333"})
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ kind, selector string }{
		{"ip", "192.0.2.1/32"},
		{"cidr", "198.51.100.0/24"},
		{"as", "AS3333"},
	}
	for i, entry := range entries {
		if entry.ID == "" || entry.Position != i || entry.Kind != want[i].kind || entry.Selector != want[i].selector {
			t.Fatalf("entry %d: %+v", i, entry)
		}
	}
	for _, inputs := range [][]string{
		nil,
		{"192.0.2.1", "192.0.2.1/32"},
		{"AS3333", "as03333"},
		{"2001:db8::1"},
	} {
		if _, err := NormalizeTargetEntries(inputs); err == nil {
			t.Fatalf("accepted invalid or duplicate entries %v", inputs)
		}
	}
}

func TestNormalizeExclusionEntries(t *testing.T) {
	entries, err := NormalizeExclusionEntries([]string{"192.0.2.1", "198.51.100.42/24"})
	if err != nil || len(entries) != 2 || entries[0].Selector != "192.0.2.1/32" || entries[1].Selector != "198.51.100.0/24" {
		t.Fatalf("entries = %+v, %v", entries, err)
	}
	for _, inputs := range [][]string{nil, {"AS3333"}, {"192.0.2.1", "192.0.2.1/32"}, {"2001:db8::1"}} {
		if _, err := NormalizeExclusionEntries(inputs); err == nil {
			t.Fatalf("accepted invalid exclusion %v", inputs)
		}
	}
}

func TestScanPlanSettingsRequireSupportedProviderAndValidOptions(t *testing.T) {
	settings := DefaultScanPlanSettings()
	if _, _, err := settings.Config([]string{"192.0.2.0/24"}); err != nil {
		t.Fatal(err)
	}
	settings.Provider = "digitalocean"
	settings.Region = "tor1"
	settings.InstanceType = "s-1vcpu-1gb"
	if config, _, err := settings.Config([]string{"192.0.2.0/24"}); err != nil || config.Provider != "digitalocean" || config.Image != "fedora-44-x64" || config.SSHAuth != "per-run-ed25519" {
		t.Fatalf("DigitalOcean configuration: %+v %v", config, err)
	}
	settings.Provider = "other"
	if _, _, err := settings.Config([]string{"192.0.2.0/24"}); err == nil {
		t.Fatal("accepted unsupported provider")
	}
	settings.Provider = "vultr"
	settings.Workers = 0
	if _, _, err := settings.Config([]string{"192.0.2.0/24"}); err == nil {
		t.Fatal("accepted zero workers")
	}
}

func TestFreshDomainSchemaConstraints(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	var version int
	if err := store.Pool.QueryRow(ctx, `SELECT version FROM masscanr.version`).Scan(&version); err != nil || version != 13 {
		t.Fatalf("schema version %d: %v", version, err)
	}
	now := time.Now().UTC()
	targetID, planID := newID(), newID()
	if _, err := store.Pool.Exec(ctx, `INSERT INTO masscanr.targets(id,name,revision,created_at,updated_at) VALUES($1,$2,1,$3,$3)`, targetID, "External Network", now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `INSERT INTO masscanr.target_entries(id,target_id,position,kind,selector,input) VALUES($1,$2,0,'ip','192.0.2.1/32','192.0.2.1')`, newID(), targetID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `INSERT INTO masscanr.target_entries(id,target_id,position,kind,selector,input) VALUES($1,$2,1,'cidr','192.0.2.1/32','192.0.2.1/32')`, newID(), targetID); err == nil {
		t.Fatal("accepted duplicate normalized selector")
	}
	set, err := store.CreatePortSet(ctx, "Web", "80")
	if err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO masscanr.scan_plans(id,target_id,name,revision,provider,settings,created_at,updated_at)
VALUES($1,$2,$3,1,$4,'{}',$5,$5)`
	if _, err := store.Pool.Exec(ctx, insert, planID, targetID, "Daily", "vultr", now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, insert, newID(), targetID, "Other", "digitalocean", now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, insert, newID(), newID(), "Bad", "vultr", now); err == nil {
		t.Fatal("accepted plan with missing Target")
	}
	if _, err := store.Pool.Exec(ctx, insert, newID(), targetID, "Bad", "other", now); err == nil {
		t.Fatal("accepted unsupported provider")
	}
	const link = `INSERT INTO masscanr.scan_plan_port_sets(scan_plan_id,port_set_id) VALUES($1,$2)`
	if _, err := store.Pool.Exec(ctx, link, planID, set.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, link, planID, newID()); err == nil {
		t.Fatal("accepted plan with missing Port Set")
	}
}

func TestVersion4ProviderConstraintMigration(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `ALTER TABLE masscanr.scan_plans DROP CONSTRAINT scan_plans_provider_check;
ALTER TABLE masscanr.scan_plans ADD CONSTRAINT scan_plans_provider_check CHECK (provider = 'vultr');
UPDATE masscanr.version SET version=4;`); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, store.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopened.Pool.Close)
	var version int
	if err := reopened.Pool.QueryRow(ctx, `SELECT version FROM masscanr.version`).Scan(&version); err != nil || version != 13 {
		t.Fatalf("migrated schema version %d: %v", version, err)
	}
	target, err := reopened.CreateTarget(ctx, "Scope", []string{"192.0.2.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	settings := DefaultScanPlanSettings()
	settings.Provider = "digitalocean"
	if _, err := reopened.CreateScanPlan(ctx, "DigitalOcean", target.ID, settings); err != nil {
		t.Fatal(err)
	}
}

func TestVersion6ScanPlanArchiveMigration(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	target, err := store.CreateTarget(ctx, "Existing scope", []string{"192.0.2.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := store.CreateScanPlan(ctx, "Existing plan", target.ID, DefaultScanPlanSettings())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `ALTER TABLE masscanr.scan_plans DROP COLUMN archived_at;
DROP TABLE masscanr.scan_plan_port_sets;
UPDATE masscanr.version SET version=6;`); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, store.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopened.Pool.Close)
	var version int
	if err := reopened.Pool.QueryRow(ctx, `SELECT version FROM masscanr.version`).Scan(&version); err != nil || version != 13 {
		t.Fatalf("migrated schema version %d: %v", version, err)
	}
	got, err := reopened.GetScanPlan(ctx, plan.ID)
	if err != nil || got.ID != plan.ID || got.ArchivedAt != nil {
		t.Fatalf("migrated plan: %+v, %v", got, err)
	}
}
