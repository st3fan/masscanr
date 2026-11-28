package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/st3fan/masscanr/internal/controller"
	"github.com/st3fan/masscanr/internal/runapi"
	"github.com/st3fan/masscanr/internal/scan"
	"github.com/st3fan/masscanr/internal/scanfile"
)

const (
	developmentWebPorts      = "80,443"
	developmentSSHPorts      = "22"
	developmentDatabasePorts = "1433,1521,3306,5432,5984,6379,9042,9200,27017"
	developmentHomeScope     = "192.168.0.0/16"
)

// Seed the display fixtures already archived so existing preflight and start
// rules keep their CIDRs out of execution. The caller owns the schema transaction.
func seedDevelopmentData(ctx context.Context, tx pgx.Tx) error {
	now := time.Now().UTC().Truncate(time.Second)
	created := now.Add(-72 * time.Hour)
	web := newPortSet("Web", developmentWebPorts, created)
	ssh := newPortSet("SSH", developmentSSHPorts, created)
	databases := newPortSet("Databases", developmentDatabasePorts, created)
	for _, set := range []PortSet{web, ssh, databases} {
		if err := insertPortSet(ctx, tx, set); err != nil {
			return err
		}
	}
	fixtures := []struct {
		target, plan string
		portSets     []PortSet
		cidrs        []string
	}{
		{"Home", "Home Databases", []PortSet{databases}, []string{developmentHomeScope}},
		{"PepsiCo", "PepsiCo Web and Databases", []PortSet{web, databases}, []string{
			"204.136.98.0/23", "204.136.96.0/23", "204.136.79.0/24",
			"204.136.78.0/24", "204.136.77.0/24", "204.136.76.0/24",
			"204.136.75.0/24", "204.136.74.0/24", "204.136.72.0/23",
		}},
		{"Bell", "Bell SSH", []PortSet{ssh}, []string{"184.150.208.0/21"}},
	}
	for _, fixture := range fixtures {
		entries, err := NormalizeTargetEntries(fixture.cidrs)
		if err != nil {
			return err
		}
		target := Target{ID: newID(), Name: fixture.target, Revision: 1, Entries: entries,
			CreatedAt: created, UpdatedAt: now, ArchivedAt: &now}
		if err = insertTarget(ctx, tx, target); err != nil {
			return err
		}
		settings := DefaultScanPlanSettings()
		settings.Workers = 1
		plan := ScanPlan{ID: newID(), TargetID: target.ID, Name: fixture.plan, Revision: 1, Settings: settings,
			CreatedAt: created, UpdatedAt: now, ArchivedAt: &now}
		slices.SortFunc(fixture.portSets, func(a, b PortSet) int { return strings.Compare(a.ID, b.ID) })
		if err = plan.setPortSets(fixture.portSets); err != nil {
			return err
		}
		if err = insertScanPlan(ctx, tx, plan); err != nil {
			return err
		}
		if target.Name == "Home" {
			config, timeouts, err := plan.Settings.Config(target.Inputs())
			if err != nil {
				return err
			}
			if err = seedDevelopmentRuns(ctx, tx, target, plan, config, timeouts, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func seedDevelopmentRuns(ctx context.Context, tx pgx.Tx, target Target, plan ScanPlan, config scan.Config, timeouts controller.Timeouts, now time.Time) error {
	config.Targets = scan.TargetUnion(config.RequestedTargets)
	manifest, err := scan.Partition(config.Targets, len(config.Ports))
	if err != nil {
		return err
	}
	workload, err := config.Intent().Workload()
	if err != nil {
		return err
	}
	preflight := Plan{
		TargetID: target.ID, TargetRevision: target.Revision, ScanPlanID: plan.ID, ScanPlanRevision: plan.Revision,
		RequestedScope: config.Targets, Config: config, Timeouts: timeouts, Workload: workload,
		ShardCount: manifest.Count, EffectiveWorkers: 1, MaxProbesPerShard: scan.MaxProbesPerShard,
		RequiresConfirmation: workload.RequiresConfirmation(),
	}
	freezePortSets(&preflight, plan.portSets)
	completedAt := now.Add(-48 * time.Hour)
	findings := []scanfile.Finding{
		{IP: netip.MustParseAddr("192.168.1.12"), Port: 5432},
		{IP: netip.MustParseAddr("192.168.1.12"), Port: 6379},
		{IP: netip.MustParseAddr("192.168.1.30"), Port: 3306},
	}
	complete := []RunWorker{
		{ID: "sample-original", IP: "192.0.2.41", Detail: "Replaced during setup"},
		{ID: "sample-replacement", IP: "192.0.2.42"},
	}
	if err = insertDevelopmentRun(ctx, tx, preflight, completedAt, complete, findings, ""); err != nil {
		return err
	}
	return insertDevelopmentRun(ctx, tx, preflight, now.Add(-24*time.Hour), []RunWorker{{ID: "sample-no-address"}},
		nil, "Sample worker never reported an IP address.")
}

func insertDevelopmentRun(ctx context.Context, tx pgx.Tx, preflight Plan, started time.Time, workers []RunWorker, findings []scanfile.Finding, failure string) error {
	preflight.ID, preflight.ExpiresAt = newID(), started.Add(10*time.Minute)
	run := Run{
		SnapshotVersion: runapi.SnapshotVersion, ID: newID(), Settled: true, Sample: true,
		TargetID: preflight.TargetID, ScanPlanID: preflight.ScanPlanID, Plan: preflight, CreatedAt: started,
		Phase: "completed", Error: failure,
		Summary: controller.Summary{ScanOutcome: "complete", CleanupOutcome: "complete", CompletedShards: preflight.ShardCount},
	}
	run.Summary.RunID = run.ID
	run.Summary.ShardCount = preflight.ShardCount
	run.Summary.Found = uint64(len(findings))
	if failure != "" {
		run.Phase, run.Summary.ScanOutcome, run.Summary.CompletedShards = "failed", "failed", 0
	}
	resultState := "none"
	if len(findings) != 0 {
		resultState = "partial"
	}
	last := workers[len(workers)-1]
	run.WorkerSnapshots = map[string]runapi.Worker{
		"1": {Slot: 1, ID: last.ID, IP: last.IP, State: run.Phase, Cleanup: "shutdown",
			AssignedShards: preflight.ShardCount, CompletedShards: run.Summary.CompletedShards,
			InstanceCount: len(workers), Found: &run.Summary.Found},
	}
	data, err := json.Marshal(run)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO masscanr.runs(id,target_id,scan_plan_id,request_key,active,result_state,
shard_count,requested_workers,effective_workers,completed_shards,data)
VALUES($1,$2,$3,$4,false,$5,$6,$7,$8,$9,$10)`,
		run.ID, run.TargetID, run.ScanPlanID, newID(), resultState, preflight.ShardCount,
		preflight.Config.Workers, preflight.EffectiveWorkers, run.Summary.CompletedShards, data); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO masscanr.run_worker_slots(run_id,slot,assigned_shards,completed_shards,next_shard,current_instance_id,state)
VALUES($1,1,$2,$3,$4,$5,$6)`, run.ID, preflight.ShardCount, run.Summary.CompletedShards,
		run.Summary.CompletedShards+1, last.ID, run.Phase); err != nil {
		return err
	}
	for i, worker := range workers {
		created := started.Add(time.Duration(i) * time.Minute)
		if _, err = tx.Exec(ctx, `INSERT INTO masscanr.run_workers(run_id,instance_id,slot,ip,state,cleanup,detail,created_at,updated_at)
VALUES($1,$2,1,$3,'shutdown','complete',$4,$5,$6)`,
			run.ID, worker.ID, worker.IP, worker.Detail, created, created.Add(time.Minute)); err != nil {
			return err
		}
	}
	for _, finding := range findings {
		finding.Target, finding.Prefix = developmentHomeScope, developmentHomeScope
		finding.Protocol, finding.State = "tcp", "open"
		finding.Timestamp = uint64(started.Add(time.Minute).Unix())
		if err = upsertResult(ctx, tx, run.ID, run.TargetID, finding); err != nil {
			return fmt.Errorf("sample finding: %w", err)
		}
	}
	return nil
}
