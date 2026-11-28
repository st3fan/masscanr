package service

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/st3fan/masscanr/internal/scanfile"
)

type vmHistorySnapshot struct {
	ID      string `json:"id"`
	IP      string `json:"ip"`
	Slot    int    `json:"slot"`
	Shard   int    `json:"shard"`
	State   string `json:"state"`
	Cleanup string `json:"cleanup"`
}

func vmHistorySnapshotIP(snapshots map[string]vmHistorySnapshot, id string) string {
	var ip string
	for _, snapshot := range snapshots {
		if snapshot.ID != id || snapshot.State == "resuming" {
			continue
		}
		if address := observedWorkerIP(snapshot.IP); address != "" {
			if ip != "" && ip != address {
				return ""
			}
			ip = address
		}
	}
	return ip
}

type vmHistoryImport struct {
	id        string
	artifact  string
	createdAt time.Time
	snapshots map[string]vmHistorySnapshot
}

type vmHistoryObservation struct {
	slot      *int
	ip        string
	state     string
	cleanup   string
	firstSeen *time.Time
	lastSeen  *time.Time
}

func vmHistorySlot(slot, shard int) *int {
	if slot > 0 {
		return &slot
	}
	if shard > 0 {
		return &shard
	}
	return nil
}

func (r vmHistoryImport) journalObservations(ctx context.Context, dir string) (map[string]vmHistoryObservation, bool) {
	observations := make(map[string]vmHistoryObservation)
	path, ok := journalPath(dir, r.id, r.artifact)
	if !ok {
		return observations, r.artifact == ""
	}
	file, err := openArtifact(path)
	if err != nil {
		return observations, false
	}
	defer file.Close()
	state, err := scanfile.ReplayWorkers(contextReader{ctx, file}, func(at time.Time, w scanfile.Worker) {
		if w.InstanceID == "" {
			return
		}
		prior, seen := observations[w.InstanceID]
		if !seen {
			prior.firstSeen = &at
		}
		prior.lastSeen = &at
		prior.slot = vmHistorySlot(w.Slot, w.Shard)
		prior.state, prior.cleanup = w.Phase, w.Cleanup
		if ip := observedWorkerIP(w.IP); ip != "" {
			prior.ip = ip
		}
		observations[w.InstanceID] = prior
	})
	if err != nil || state.Header == nil || state.Header.RunID != r.id {
		return make(map[string]vmHistoryObservation), false
	}
	return observations, !state.Truncated
}

func (s *Store) importVMHistory(ctx context.Context, dir string, run vmHistoryImport) error {
	observations, complete := run.journalObservations(ctx, dir)
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(run.snapshots)) {
		w := run.snapshots[key]
		if w.ID == "" {
			continue
		}
		observation, exists := observations[w.ID]
		if !exists {
			observation.slot = vmHistorySlot(w.Slot, w.Shard)
			observation.state, observation.cleanup = w.State, w.Cleanup
			switch w.Cleanup {
			case "shutdown":
				observation.cleanup = "complete"
			case "cleanup failed":
				observation.cleanup = "incomplete"
			}
		}
		if observation.ip == "" {
			observation.ip = vmHistorySnapshotIP(run.snapshots, w.ID)
		}
		observations[w.ID] = observation
	}

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	for id, w := range observations {
		sortAt := run.createdAt
		if w.firstSeen != nil {
			sortAt = *w.firstSeen
		}
		_, err = tx.Exec(ctx, `
INSERT INTO masscanr.vm_history_evidence AS old
    (run_id, instance_id, slot, ip, state, cleanup, first_seen_at, last_seen_at, sort_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
ON CONFLICT (run_id, instance_id) DO UPDATE SET
    slot = COALESCE(EXCLUDED.slot, old.slot),
    ip = COALESCE(NULLIF(EXCLUDED.ip, ''), old.ip),
    state = EXCLUDED.state, cleanup = EXCLUDED.cleanup,
    first_seen_at = EXCLUDED.first_seen_at, last_seen_at = EXCLUDED.last_seen_at
WHERE old.last_seen_at IS NULL OR EXCLUDED.last_seen_at >= old.last_seen_at`,
			run.id, id, w.slot, w.ip, w.state, w.cleanup, w.firstSeen, w.lastSeen, sortAt)
		if err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `
UPDATE masscanr.runs
SET vm_history_retry_at = CASE WHEN $2 THEN 'infinity' ELSE now() + interval '1 day' END
WHERE id=$1`, run.id, complete); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Only settled runs have stable journals. Read one batch at a time and record
// progress atomically with the evidence so a restart can pick up where it left off.
func (s *Store) importVMHistoryBatch(ctx context.Context, dir string) (int, error) {
	rows, err := s.Pool.Query(ctx, `
SELECT r.id, COALESCE(r.data->>'artifact', ''),
       COALESCE((r.data->>'created_at')::timestamptz, '0001-01-01'::timestamptz),
       r.data->'worker_snapshots'
FROM masscanr.runs r
WHERE NOT r.active AND r.vm_history_retry_at <> 'infinity' AND r.vm_history_retry_at <= now()
ORDER BY r.vm_history_retry_at, r.id
LIMIT 20`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var batch []vmHistoryImport
	for rows.Next() {
		var run vmHistoryImport
		if err = rows.Scan(&run.id, &run.artifact, &run.createdAt, &run.snapshots); err != nil {
			return 0, err
		}
		batch = append(batch, run)
	}
	if err = rows.Err(); err != nil {
		return 0, err
	}
	for _, run := range batch {
		if err = s.importVMHistory(ctx, dir, run); err != nil {
			return 0, err
		}
	}
	return len(batch), nil
}

func (s *Store) runVMHistoryImport(ctx context.Context, dir string) {
	for ctx.Err() == nil {
		count, err := s.importVMHistoryBatch(ctx, dir)
		if err == nil && count > 0 {
			continue
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("VM history import could not continue")
		}
		timer := time.NewTimer(time.Minute)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
}
