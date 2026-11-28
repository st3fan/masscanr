package service

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/st3fan/masscanr/internal/runapi"
	"github.com/st3fan/masscanr/internal/scan"
	"github.com/st3fan/masscanr/internal/scanfile"
)

func TestVMHistoryAcrossRuns(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	id, manifest, targets := shardStoreRun(t, store)
	dir := t.TempDir()
	path := filepath.Join(dir, id+".scan")
	created := time.Date(2025, 3, 20, 12, 0, 0, 0, time.UTC)
	if _, _, err := store.InitShardRun(ctx, id, manifest, 1); err != nil {
		t.Fatal(err)
	}
	if err := store.mutateRun(ctx, id, func(r *Run) {
		r.Artifact, r.CreatedAt = path, created
		r.Plan.Config.Provider, r.Plan.Config.Region = "vultr", "atl"
		r.Plan.Config.InstanceType = "vc2-1c-1gb"
		r.WorkerSnapshots = map[string]runapi.Worker{
			"1": {Slot: 1, ID: "snapshot-ip", IP: "192.0.2.30"},
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `
INSERT INTO masscanr.run_workers(run_id, instance_id, slot, ip, state, cleanup, created_at, updated_at)
VALUES ($1,'vultr-original',1,'0.0.0.0','shutdown','complete',$2,$2),
       ($1,'vultr-replacement',1,'192.0.2.20','shutdown','complete',$2,$2),
       ($1,'snapshot-ip',1,'','cleanup failed','incomplete',$2,$2),
       ($1,'unknown',1,'0.0.0.0','failed','complete',$2,$2)`, id, created.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	writeVMHistoryJournal(t, path, id, created, targets, []scanfile.Worker{
		{Slot: 1, InstanceID: "vultr-original", IP: "0.0.0.0", Phase: "booting", Cleanup: "pending"},
		{Slot: 1, InstanceID: "vultr-original", IP: "192.0.2.10", Phase: "preparing", Cleanup: "pending"},
		{Slot: 1, InstanceID: "vultr-original", IP: "0.0.0.0", Phase: "shutdown", Cleanup: "complete"},
		{InstanceID: "journal-only", IP: "192.0.2.40", Phase: "shutdown", Cleanup: "complete"},
	}, nil)
	if _, err := store.Pool.Exec(ctx, `UPDATE masscanr.runs SET active=false WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}

	otherRunID := newID()
	otherRun := Run{
		ID: otherRunID, CreatedAt: created.Add(3 * time.Hour),
		Plan: Plan{Config: scan.Config{Provider: "digitalocean", Region: "nyc3", InstanceType: "s-1vcpu-1gb", Image: "fedora-44-x64"}},
		WorkerSnapshots: map[string]runapi.Worker{
			"1": {Slot: 1, ID: "unknown", IP: "192.0.2.50", State: "failed", Cleanup: "shutdown"},
		},
	}
	body, err := json.Marshal(otherRun)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `
INSERT INTO masscanr.runs(id, target_id, scan_plan_id, request_key, active, data)
SELECT $1, target_id, scan_plan_id, $1, false, $2 FROM masscanr.runs WHERE id=$3`, otherRunID, body, id); err != nil {
		t.Fatal(err)
	}

	// Existing PostgreSQL data is queryable immediately after schema upgrade.
	entries, err := store.listVMHistory(ctx, vmHistoryCursor{}, 20)
	if err != nil || len(entries) != 4 || entries[2].IP != "" || entries[3].IP != "192.0.2.30" {
		t.Fatalf("before import = %+v, %v", entries, err)
	}
	if n, err := store.importVMHistoryBatch(ctx, dir); err != nil || n != 2 {
		t.Fatalf("imported %d runs: %v", n, err)
	}
	if n, err := store.importVMHistoryBatch(ctx, dir); err != nil || n != 0 {
		t.Fatalf("re-imported %d runs: %v", n, err)
	}

	manager := &Manager{Store: store}
	api := &API{Store: store}
	api.Extra = func(app *fiber.App) { manager.Routes(api, app) }
	app := api.Handler()
	var gotIDs, gotIPs []string
	next := vmHistoryPath + "?limit=2"
	for page := 0; page < 3; page++ {
		response := request(app, "GET", next, "")
		if response.Code != 200 || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("page %d status=%d body=%s", page, response.Code, response.Body)
		}
		var doc struct {
			Data []struct {
				ID            string                                  `json:"id"`
				Type          string                                  `json:"type"`
				Attributes    VMHistoryEntry                          `json:"attributes"`
				Relationships map[string]map[string]map[string]string `json:"relationships"`
			} `json:"data"`
			Links map[string]string `json:"links"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		for _, row := range doc.Data {
			entry := row.Attributes
			if row.Type != "vm-history" || row.Relationships["run"]["data"]["id"] != entry.RunID {
				t.Fatalf("incorrect run linkage: %+v", row)
			}
			gotIDs = append(gotIDs, row.ID)
			gotIPs = append(gotIPs, entry.IP)
			switch {
			case entry.RunID == otherRunID:
				if entry.Provider != "digitalocean" || entry.Image != "fedora-44-x64" || entry.Region != "nyc3" ||
					entry.InstanceType != "s-1vcpu-1gb" || entry.Cleanup != "complete" || entry.FirstSeenAt != nil {
					t.Fatalf("snapshot-only DigitalOcean VM: %+v", entry)
				}
			case entry.InstanceID == "journal-only":
				if entry.Slot != nil || entry.FirstSeenAt == nil || !entry.FirstSeenAt.Equal(created.Add(4*time.Minute)) {
					t.Fatalf("journal-only VM: %+v", entry)
				}
			case entry.InstanceID == "vultr-original":
				if entry.Provider != "vultr" || entry.InstanceType != "vc2-1c-1gb" || entry.Cleanup != "complete" {
					t.Fatalf("deleted Vultr VM: %+v", entry)
				}
			}
		}
		next = doc.Links["next"]
	}
	wantIDs := []string{otherRunID + "/unknown", id + "/vultr-replacement", id + "/vultr-original", id + "/unknown", id + "/snapshot-ip", id + "/journal-only"}
	wantIPs := []string{"192.0.2.50", "192.0.2.20", "192.0.2.10", "", "192.0.2.30", "192.0.2.40"}
	if !reflect.DeepEqual(gotIDs, wantIDs) || !reflect.DeepEqual(gotIPs, wantIPs) || next != "" {
		t.Fatalf("IDs=%v IPs=%v next=%q", gotIDs, gotIPs, next)
	}
	for _, query := range []string{"?limit=0", "?after=bad-cursor"} {
		if response := request(app, "GET", vmHistoryPath+query, ""); response.Code != 400 {
			t.Fatalf("%s: status=%d body=%s", query, response.Code, response.Body)
		}
	}
}

func TestVMHistoryJournalValidation(t *testing.T) {
	dir := t.TempDir()
	created := time.Date(2025, 3, 20, 12, 0, 0, 0, time.UTC)
	targets := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	id := newID()
	path := filepath.Join(dir, id+".scan")
	run := vmHistoryImport{id: id, artifact: path, createdAt: created}
	workers := []scanfile.Worker{{Slot: 1, InstanceID: "prior", IP: "192.0.2.60", Phase: "preparing", Cleanup: "pending"}}
	for _, test := range []struct {
		name     string
		journal  string
		tail     string
		count    int
		complete bool
	}{
		{name: "foreign journal", journal: newID()},
		{name: "invalid record", journal: id, tail: "{}\n"},
		{name: "truncated tail", journal: id, tail: "{", count: 1},
		{name: "valid retained journal", journal: id, count: 1, complete: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			writeVMHistoryJournal(t, path, test.journal, created, targets, workers, []byte(test.tail))
			observations, complete := run.journalObservations(t.Context(), dir)
			if len(observations) != test.count || complete != test.complete {
				t.Fatalf("observations=%+v complete=%t", observations, complete)
			}
		})
	}
}

func writeVMHistoryJournal(t *testing.T, path, id string, created time.Time, targets []netip.Prefix, workers []scanfile.Worker, tail []byte) {
	t.Helper()
	header := scanfile.Header{
		Format: scanfile.Format, Schema: scanfile.ShardedSchema, RunID: id, CreatedAt: created,
		ControllerVersion: "test", Label: "masscanr", OwnershipTag: "masscanr-run-" + id,
		Config: scanfile.Config{
			RequestedTargets: scan.DirectTargets(targets), Targets: targets, Ports: "80", Backend: "masscan",
			Seed: "7", RequestedWorkers: 1, Workers: 1, ShardCount: 1, PartitionVersion: scan.PartitionVersion,
			MaxProbesPerUnit: scan.MaxProbesPerShard, Rate: 1000, Provider: "vultr", Region: "atl",
			InstanceType: "vc2-1c-1gb", Output: path,
			Timeouts: map[string]string{"create": "1s", "ready": "1s", "prepare": "1s", "scan": "1s", "cleanup": "1s", "delete": "1s", "poll": "1s"},
		},
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	if err := encoder.Encode(scanfile.Record{Type: "scan", Seq: 1, At: created, Scan: &header}); err != nil {
		t.Fatal(err)
	}
	for i, worker := range workers {
		record := scanfile.Record{Type: "worker", Seq: uint64(i) + 2, At: created.Add(time.Duration(i+1) * time.Minute), Worker: &worker}
		if err := encoder.Encode(record); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, append(buf.Bytes(), tail...), 0600); err != nil {
		t.Fatal(err)
	}
}
