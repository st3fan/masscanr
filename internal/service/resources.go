package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/st3fan/masscanr/internal/scan"
)

func validName(name string) bool { return strings.TrimSpace(name) != "" && len(name) <= 200 }

func (s *Store) CreateTarget(ctx context.Context, name string, inputs []string) (Target, error) {
	if !validName(name) {
		return Target{}, fmt.Errorf("target name must contain 1..200 bytes")
	}
	entries, err := NormalizeTargetEntries(inputs)
	if err != nil {
		return Target{}, err
	}
	now := time.Now().UTC()
	target := Target{ID: newID(), Name: strings.TrimSpace(name), Revision: 1, CreatedAt: now, UpdatedAt: now, Entries: entries}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		return insertTarget(ctx, tx, target)
	})
	return target, err
}

func insertTarget(ctx context.Context, tx pgx.Tx, target Target) error {
	if _, err := tx.Exec(ctx, `INSERT INTO masscanr.targets(id,name,revision,created_at,updated_at,archived_at,sample) VALUES($1,$2,$3,$4,$5,$6,$7)`,
		target.ID, target.Name, target.Revision, target.CreatedAt, target.UpdatedAt, target.ArchivedAt, target.Sample); err != nil {
		return targetNameConflict(err)
	}
	return writeTargetEntries(ctx, tx, target)
}

func targetNameConflict(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "targets_name_unique" {
		return fmt.Errorf("%w: target name already exists", ErrConflict)
	}
	return err
}

func writeTargetEntries(ctx context.Context, tx pgx.Tx, target Target) error {
	for _, entry := range target.Entries {
		if _, err := tx.Exec(ctx, `INSERT INTO masscanr.target_entries(id,target_id,position,kind,selector,input) VALUES($1,$2,$3,$4,$5,$6)`, entry.ID, target.ID, entry.Position, entry.Kind, entry.Selector, entry.Input); err != nil {
			return err
		}
	}
	return nil
}

func readTarget(ctx context.Context, tx pgx.Tx, id string) (Target, error) {
	var target Target
	err := tx.QueryRow(ctx, `SELECT id,name,revision,created_at,updated_at,archived_at,sample FROM masscanr.targets WHERE id=$1`, id).Scan(&target.ID, &target.Name, &target.Revision, &target.CreatedAt, &target.UpdatedAt, &target.ArchivedAt, &target.Sample)
	if errors.Is(err, pgx.ErrNoRows) {
		return Target{}, ErrNotFound
	}
	if err != nil {
		return Target{}, err
	}
	rows, err := tx.Query(ctx, `SELECT id,position,kind,selector,input FROM masscanr.target_entries WHERE target_id=$1 ORDER BY position`, id)
	if err != nil {
		return Target{}, err
	}
	defer rows.Close()
	target.Entries = []TargetEntry{}
	for rows.Next() {
		var entry TargetEntry
		if err = rows.Scan(&entry.ID, &entry.Position, &entry.Kind, &entry.Selector, &entry.Input); err != nil {
			return Target{}, err
		}
		target.Entries = append(target.Entries, entry)
	}
	return target, rows.Err()
}

func (s *Store) GetTarget(ctx context.Context, id string) (Target, error) {
	var target Target
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var e error
		target, e = readTarget(ctx, tx, id)
		return e
	})
	return target, err
}

func (s *Store) GetTargetByName(ctx context.Context, name string) (Target, error) {
	name = strings.TrimSpace(name)
	if !validName(name) {
		return Target{}, ErrNotFound
	}
	var target Target
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var id string
		if e := tx.QueryRow(ctx, `SELECT id FROM masscanr.targets WHERE lower(btrim(name))=lower($1)`, name).Scan(&id); e != nil {
			if errors.Is(e, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return e
		}
		var e error
		target, e = readTarget(ctx, tx, id)
		return e
	})
	return target, err
}

type TargetPatch struct {
	Entries  *[]string `json:"entries"`
	Archived *bool     `json:"archived"`
}

func (s *Store) UpdateTarget(ctx context.Context, id string, revision int64, patch TargetPatch) (Target, error) {
	if revision < 1 || patch.Entries == nil && patch.Archived == nil {
		return Target{}, fmt.Errorf("revision and changed attributes are required")
	}
	var updated Target
	err := s.tx(ctx, func(tx pgx.Tx) error {
		old, err := readTarget(ctx, tx, id)
		if err != nil {
			return err
		}
		if old.Revision != revision || old.ArchivedAt != nil {
			return ErrConflict
		}
		updated = old
		if patch.Entries != nil {
			entries, e := NormalizeTargetEntries(*patch.Entries)
			if e != nil {
				return e
			}
			existing := make(map[string]string, len(old.Entries))
			for _, entry := range old.Entries {
				existing[entry.Selector] = entry.ID
			}
			for i := range entries {
				if id := existing[entries[i].Selector]; id != "" {
					entries[i].ID = id
				}
			}
			updated.Entries = entries
		}
		if patch.Archived != nil {
			if !*patch.Archived {
				return fmt.Errorf("archived may only be set to true")
			}
			now := time.Now().UTC()
			updated.ArchivedAt = &now
		}
		updated.Revision++
		updated.UpdatedAt = time.Now().UTC()
		if _, err = tx.Exec(ctx, `UPDATE masscanr.targets SET revision=$2,updated_at=$3,archived_at=$4 WHERE id=$1`, updated.ID, updated.Revision, updated.UpdatedAt, updated.ArchivedAt); err != nil {
			return err
		}
		if patch.Entries != nil {
			if _, err = tx.Exec(ctx, `DELETE FROM masscanr.target_entries WHERE target_id=$1`, updated.ID); err != nil {
				return err
			}
			return writeTargetEntries(ctx, tx, updated)
		}
		return nil
	})
	return updated, err
}

func (s *Store) ListTargets(ctx context.Context, after string, limit int) ([]Target, error) {
	ids, err := s.listResourceIDs(ctx, "targets", after, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Target, 0, len(ids))
	for _, id := range ids {
		target, err := s.GetTarget(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, target)
	}
	return out, nil
}

func validatePlanExclusions(ctx context.Context, tx pgx.Tx, ids []string) ([]string, error) {
	if len(ids) > scan.MaxExclusionResources {
		return nil, fmt.Errorf("scan plan exceeds %d exclusions", scan.MaxExclusionResources)
	}
	ordered := slices.Clone(ids)
	slices.Sort(ordered)
	total := 0
	for i, id := range ordered {
		if id == "" || i > 0 && id == ordered[i-1] {
			return nil, fmt.Errorf("duplicate or empty exclusion reference")
		}
		exclusion, err := readExclusion(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if exclusion.ArchivedAt != nil {
			return nil, ErrConflict
		}
		total += len(exclusion.Entries)
		if total > scan.MaxExclusionSelectors {
			return nil, fmt.Errorf("exclusion selectors exceed %d", scan.MaxExclusionSelectors)
		}
	}
	return ordered, nil
}

func writePlanExclusions(ctx context.Context, tx pgx.Tx, plan ScanPlan) error {
	for i, id := range plan.ExclusionIDs {
		if _, err := tx.Exec(ctx, `INSERT INTO masscanr.scan_plan_exclusions(scan_plan_id,exclusion_id,position) VALUES($1,$2,$3)`, plan.ID, id, i); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CreateScanPlan(ctx context.Context, name, targetID string, settings ScanPlanSettings, exclusionIDs ...string) (ScanPlan, error) {
	return s.createScanPlan(ctx, name, targetID, nil, settings, exclusionIDs)
}

func (s *Store) createScanPlan(ctx context.Context, name, targetID string, portSetIDs []string, settings ScanPlanSettings, exclusionIDs []string) (ScanPlan, error) {
	if !validName(name) {
		return ScanPlan{}, fmt.Errorf("scan plan name must contain 1..200 bytes")
	}
	now := time.Now().UTC()
	plan := ScanPlan{ID: newID(), TargetID: targetID, Name: strings.TrimSpace(name), Revision: 1, CreatedAt: now, UpdatedAt: now, Settings: settings}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		target, e := readTarget(ctx, tx, targetID)
		if e != nil {
			return e
		}
		if target.ArchivedAt != nil {
			return ErrConflict
		}
		if e = bindPlanPortSets(ctx, tx, &plan, nil, portSetIDs, true); e != nil {
			return e
		}
		if _, _, e = plan.Settings.Config(target.Inputs()); e != nil {
			return invalidPlanSettings{e}
		}
		plan.ExclusionIDs, e = validatePlanExclusions(ctx, tx, exclusionIDs)
		if e != nil {
			return e
		}
		return insertScanPlan(ctx, tx, plan)
	})
	return plan, err
}

func insertScanPlan(ctx context.Context, tx pgx.Tx, plan ScanPlan) error {
	data, err := json.Marshal(plan.Settings)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO masscanr.scan_plans(id,target_id,name,revision,provider,settings,created_at,updated_at,archived_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, plan.ID, plan.TargetID, plan.Name, plan.Revision, plan.Settings.Provider,
		data, plan.CreatedAt, plan.UpdatedAt, plan.ArchivedAt)
	if err != nil {
		return err
	}
	if err = writePlanPortSets(ctx, tx, plan); err != nil {
		return err
	}
	return writePlanExclusions(ctx, tx, plan)
}

func readScanPlan(ctx context.Context, tx pgx.Tx, id string) (ScanPlan, error) {
	return readScanPlanQuery(ctx, tx, id, false)
}

func readScanPlanLocked(ctx context.Context, tx pgx.Tx, id string) (ScanPlan, error) {
	return readScanPlanQuery(ctx, tx, id, true)
}

func readScanPlanQuery(ctx context.Context, tx pgx.Tx, id string, locked bool) (ScanPlan, error) {
	var plan ScanPlan
	var settings []byte
	query := `SELECT p.id,p.target_id,p.name,p.revision,p.settings,p.created_at,p.updated_at,p.archived_at
FROM masscanr.scan_plans p WHERE p.id=$1`
	if locked {
		query += ` FOR UPDATE OF p`
	}
	err := tx.QueryRow(ctx, query, id).Scan(&plan.ID, &plan.TargetID, &plan.Name, &plan.Revision,
		&settings, &plan.CreatedAt, &plan.UpdatedAt, &plan.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ScanPlan{}, ErrNotFound
	}
	if err != nil {
		return ScanPlan{}, err
	}
	if err = json.Unmarshal(settings, &plan.Settings); err != nil {
		return ScanPlan{}, err
	}
	sets, err := queryPortSets(ctx, tx, `SELECT `+portSetColumns+`
FROM masscanr.port_sets WHERE id IN (
    SELECT port_set_id FROM masscanr.scan_plan_port_sets WHERE scan_plan_id=$1
) ORDER BY id`, id)
	if err != nil {
		return ScanPlan{}, err
	}
	if err = plan.setPortSets(sets); err != nil {
		return ScanPlan{}, err
	}
	rows, err := tx.Query(ctx, `SELECT exclusion_id FROM masscanr.scan_plan_exclusions WHERE scan_plan_id=$1 ORDER BY position`, id)
	if err != nil {
		return ScanPlan{}, err
	}
	defer rows.Close()
	plan.ExclusionIDs = []string{}
	for rows.Next() {
		var exclusionID string
		if err = rows.Scan(&exclusionID); err != nil {
			return ScanPlan{}, err
		}
		plan.ExclusionIDs = append(plan.ExclusionIDs, exclusionID)
	}
	return plan, rows.Err()
}

func (s *Store) GetScanPlan(ctx context.Context, id string) (ScanPlan, error) {
	var plan ScanPlan
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var e error
		plan, e = readScanPlan(ctx, tx, id)
		return e
	})
	return plan, err
}

func (s *Store) UpdateScanPlan(ctx context.Context, plan ScanPlan, revision int64) (ScanPlan, error) {
	return s.updateScanPlan(ctx, plan, revision, nil, true)
}

func (s *Store) updateScanPlan(ctx context.Context, plan ScanPlan, revision int64, portSetIDs []string, inline bool) (ScanPlan, error) {
	if revision < 1 || !validName(plan.Name) {
		return ScanPlan{}, fmt.Errorf("revision and scan plan name are required")
	}
	err := s.tx(ctx, func(tx pgx.Tx) error {
		old, e := readScanPlanLocked(ctx, tx, plan.ID)
		if e != nil {
			return e
		}
		if old.Revision != revision || old.ArchivedAt != nil {
			return ErrConflict
		}
		target, e := readTarget(ctx, tx, plan.TargetID)
		if e != nil {
			return e
		}
		// Existing plans are editable while their archived targets block execution.
		if target.ArchivedAt != nil && target.ID != old.TargetID {
			return ErrConflict
		}
		plan.UpdatedAt = time.Now().UTC()
		if e = bindPlanPortSets(ctx, tx, &plan, &old, portSetIDs, inline); e != nil {
			return e
		}
		if _, _, e = plan.Settings.Config(target.Inputs()); e != nil {
			return invalidPlanSettings{e}
		}
		plan.ExclusionIDs, e = validatePlanExclusions(ctx, tx, plan.ExclusionIDs)
		if e != nil {
			return e
		}
		data, e := json.Marshal(plan.Settings)
		if e != nil {
			return e
		}
		plan.Name = strings.TrimSpace(plan.Name)
		plan.Revision = revision + 1
		plan.CreatedAt = old.CreatedAt
		_, e = tx.Exec(ctx, `UPDATE masscanr.scan_plans SET target_id=$2,name=$3,revision=$4,provider=$5,settings=$6,updated_at=$7 WHERE id=$1`,
			plan.ID, plan.TargetID, plan.Name, plan.Revision, plan.Settings.Provider, data, plan.UpdatedAt)
		if e != nil {
			return e
		}
		if !slices.Equal(old.PortSetIDs, plan.PortSetIDs) {
			if _, e = tx.Exec(ctx, `DELETE FROM masscanr.scan_plan_port_sets WHERE scan_plan_id=$1`, plan.ID); e != nil {
				return e
			}
			if e = writePlanPortSets(ctx, tx, plan); e != nil {
				return e
			}
		}
		if _, e = tx.Exec(ctx, `DELETE FROM masscanr.scan_plan_exclusions WHERE scan_plan_id=$1`, plan.ID); e != nil {
			return e
		}
		return writePlanExclusions(ctx, tx, plan)
	})
	return plan, err
}

func (s *Store) ArchiveScanPlan(ctx context.Context, id string, revision int64) (ScanPlan, error) {
	if revision < 1 {
		return ScanPlan{}, fmt.Errorf("revision is required")
	}
	var plan ScanPlan
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var e error
		plan, e = readScanPlanLocked(ctx, tx, id)
		if e != nil {
			return e
		}
		if plan.Revision != revision || plan.ArchivedAt != nil {
			return ErrConflict
		}
		now := time.Now().UTC()
		plan.Revision++
		plan.UpdatedAt = now
		plan.ArchivedAt = &now
		_, e = tx.Exec(ctx, `UPDATE masscanr.scan_plans SET revision=$2,updated_at=$3,archived_at=$3 WHERE id=$1`, id, plan.Revision, now)
		return e
	})
	return plan, err
}

func (s *Store) ListScanPlans(ctx context.Context, after string, limit int) ([]ScanPlan, error) {
	ids, err := s.listResourceIDs(ctx, "scan_plans", after, limit)
	if err != nil {
		return nil, err
	}
	out := make([]ScanPlan, 0, len(ids))
	for _, id := range ids {
		plan, err := s.GetScanPlan(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, plan)
	}
	return out, nil
}

func (s *Store) listResourceIDs(ctx context.Context, table, after string, limit int) ([]string, error) {
	if table != "targets" && table != "scan_plans" && table != "exclusions" || limit < 1 || limit > 1000 {
		return nil, fmt.Errorf("invalid resource list")
	}
	rows, err := s.Pool.Query(ctx, `SELECT id FROM masscanr.`+table+` WHERE id>$1 ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
