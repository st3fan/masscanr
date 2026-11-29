package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/st3fan/masscanr/internal/runapi"
	"github.com/st3fan/masscanr/internal/scan"
)

type PortSet struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Ports      string     `json:"ports"`
	Revision   int64      `json:"revision"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	ArchivedAt *time.Time `json:"archived_at"`
}

func normalizePortSpec(ports string) (string, error) {
	parsed, err := scan.ParsePorts(ports)
	if err != nil {
		return "", err
	}
	return (scan.Config{Ports: parsed}).PortSpec(), nil
}

func newPortSet(name, ports string, now time.Time) PortSet {
	return PortSet{ID: newID(), Name: strings.TrimSpace(name), Ports: ports, Revision: 1, CreatedAt: now, UpdatedAt: now}
}

func insertPortSet(ctx context.Context, tx pgx.Tx, set PortSet) error {
	_, err := tx.Exec(ctx, `INSERT INTO masscanr.port_sets(id,name,ports,revision,created_at,updated_at)
VALUES($1,$2,$3,$4,$5,$6)`, set.ID, set.Name, set.Ports, set.Revision, set.CreatedAt, set.UpdatedAt)
	return err
}

const portSetColumns = "id,name,ports,revision,created_at,updated_at,archived_at"

func scanPortSet(row pgx.Row) (PortSet, error) {
	var set PortSet
	err := row.Scan(&set.ID, &set.Name, &set.Ports, &set.Revision, &set.CreatedAt, &set.UpdatedAt, &set.ArchivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return set, err
}

func readPortSet(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, id string) (PortSet, error) {
	return scanPortSet(db.QueryRow(ctx, `SELECT `+portSetColumns+` FROM masscanr.port_sets WHERE id=$1`, id))
}

func (s *Store) GetPortSet(ctx context.Context, id string) (PortSet, error) {
	return readPortSet(ctx, s.Pool, id)
}

func (s *Store) ListPortSets(ctx context.Context, after string, limit int) ([]PortSet, error) {
	if limit < 1 || limit > 1000 {
		return nil, fmt.Errorf("limit must be 1..1000")
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+portSetColumns+` FROM masscanr.port_sets WHERE id>$1 ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sets := []PortSet{}
	for rows.Next() {
		set, err := scanPortSet(rows)
		if err != nil {
			return nil, err
		}
		sets = append(sets, set)
	}
	return sets, rows.Err()
}

func (s *Store) CreatePortSet(ctx context.Context, name, ports string) (PortSet, error) {
	if !validName(name) {
		return PortSet{}, fmt.Errorf("port set name must contain 1..200 bytes")
	}
	ports, err := normalizePortSpec(ports)
	if err != nil {
		return PortSet{}, err
	}
	set := newPortSet(name, ports, time.Now().UTC())
	err = s.tx(ctx, func(tx pgx.Tx) error { return insertPortSet(ctx, tx, set) })
	return set, err
}

type PortSetPatch struct {
	Revision int64   `json:"revision"`
	Name     *string `json:"name"`
	Ports    *string `json:"ports"`
	Archived *bool   `json:"archived"`
}

func (patch PortSetPatch) validate() error {
	if patch.Revision < 1 || patch.Name == nil && patch.Ports == nil && patch.Archived == nil {
		return fmt.Errorf("revision and changed attributes are required")
	}
	if patch.Name != nil && !validName(*patch.Name) {
		return fmt.Errorf("port set name must contain 1..200 bytes")
	}
	if patch.Archived != nil && (!*patch.Archived || patch.Name != nil || patch.Ports != nil) {
		return fmt.Errorf("archived may only be set to true on its own")
	}
	if patch.Ports != nil {
		_, err := normalizePortSpec(*patch.Ports)
		return err
	}
	return nil
}

func (s *Store) UpdatePortSet(ctx context.Context, id string, patch PortSetPatch) (PortSet, error) {
	if err := patch.validate(); err != nil {
		return PortSet{}, err
	}
	var set PortSet
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		set, err = readPortSet(ctx, tx, id)
		if err != nil {
			return err
		}
		if set.Revision != patch.Revision || set.ArchivedAt != nil {
			return ErrConflict
		}
		if patch.Name != nil {
			set.Name = strings.TrimSpace(*patch.Name)
		}
		if patch.Ports != nil {
			set.Ports, err = normalizePortSpec(*patch.Ports)
			if err != nil {
				return err
			}
		}
		set.Revision++
		set.UpdatedAt = time.Now().UTC()
		if patch.Archived != nil {
			set.ArchivedAt = &set.UpdatedAt
		}
		_, err = tx.Exec(ctx, `UPDATE masscanr.port_sets SET name=$2,ports=$3,revision=$4,updated_at=$5,archived_at=$6 WHERE id=$1`,
			set.ID, set.Name, set.Ports, set.Revision, set.UpdatedAt, set.ArchivedAt)
		return err
	})
	return set, err
}

// Apply the linked sets in ID order so selection order never affects scope.
func (plan *ScanPlan) setPortSets(sets []PortSet) error {
	if len(sets) == 0 {
		return fmt.Errorf("scan plan requires at least one Port Set")
	}
	plan.portSets = sets
	plan.PortSetID = ""
	plan.PortSetIDs = make([]string, 0, len(sets))
	plan.ArchivedPortSetIDs = nil
	specs := make([]string, 0, len(sets))
	for _, set := range sets {
		plan.PortSetIDs = append(plan.PortSetIDs, set.ID)
		specs = append(specs, set.Ports)
		if set.ArchivedAt != nil {
			plan.ArchivedPortSetIDs = append(plan.ArchivedPortSetIDs, set.ID)
		}
	}
	if len(sets) == 1 {
		plan.PortSetID = sets[0].ID
		plan.Settings.Ports = sets[0].Ports
		return nil
	}
	ports, err := normalizePortSpec(strings.Join(specs, ","))
	if err == nil {
		plan.Settings.Ports = ports
	}
	return err
}

func queryPortSets(ctx context.Context, tx pgx.Tx, query string, arg any) ([]PortSet, error) {
	rows, err := tx.Query(ctx, query, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sets []PortSet
	for rows.Next() {
		set, err := scanPortSet(rows)
		if err != nil {
			return nil, err
		}
		sets = append(sets, set)
	}
	return sets, rows.Err()
}

// Resolve the selection inside the plan write transaction. Legacy inline
// edits get a separate set so they cannot change another plan's scope.
func bindPlanPortSets(ctx context.Context, tx pgx.Tx, plan *ScanPlan, previous *ScanPlan, selectedIDs []string, inline bool) error {
	if selectedIDs != nil {
		sets, err := queryPortSets(ctx, tx, `SELECT `+portSetColumns+`
FROM masscanr.port_sets WHERE id=ANY($1) ORDER BY id`, selectedIDs)
		if err != nil {
			return err
		}
		if len(sets) != len(selectedIDs) {
			return ErrNotFound
		}
		if err = plan.setPortSets(sets); err != nil {
			return err
		}
		if len(plan.ArchivedPortSetIDs) > 0 {
			return fmt.Errorf("%w: select active Port Sets", ErrConflict)
		}
		return nil
	}
	if previous != nil && !inline {
		return plan.setPortSets(previous.portSets)
	}
	ports, err := normalizePortSpec(plan.Settings.Ports)
	if err != nil {
		return invalidPlanSettings{err}
	}
	if previous != nil {
		prior, err := normalizePortSpec(previous.Settings.Ports)
		if err != nil {
			return err
		}
		if ports == prior {
			return plan.setPortSets(previous.portSets)
		}
		if len(previous.PortSetIDs) > 1 {
			return fmt.Errorf("%w: use port_set_ids to change a multi-set selection", ErrConflict)
		}
	}
	set := newPortSet(plan.Name, ports, plan.UpdatedAt)
	if err = insertPortSet(ctx, tx, set); err != nil {
		return err
	}
	return plan.setPortSets([]PortSet{set})
}

func writePlanPortSets(ctx context.Context, tx pgx.Tx, plan ScanPlan) error {
	_, err := tx.Exec(ctx, `INSERT INTO masscanr.scan_plan_port_sets(scan_plan_id,port_set_id)
SELECT $1,unnest($2::text[])`, plan.ID, plan.PortSetIDs)
	return err
}

func freezePortSets(preflight *Plan, sets []PortSet) {
	preflight.PortSets = make([]runapi.PortSetSnapshot, 0, len(sets))
	for _, set := range sets {
		preflight.PortSets = append(preflight.PortSets, runapi.PortSetSnapshot{ID: set.ID, Name: set.Name, Revision: set.Revision})
	}
	if len(sets) == 1 {
		set := sets[0]
		preflight.PortSetID, preflight.PortSetName, preflight.PortSetRevision = set.ID, set.Name, set.Revision
	}
}

func validateFrozenPortSets(plan ScanPlan, preflight Plan) error {
	if len(plan.ArchivedPortSetIDs) > 0 {
		return ErrConflict
	}
	var current Plan
	freezePortSets(&current, plan.portSets)
	if len(preflight.PortSets) == 0 {
		// Previously frozen single-set reviews remain valid with identical scope.
		if current.PortSetID == "" || current.PortSetID != preflight.PortSetID || current.PortSetRevision != preflight.PortSetRevision {
			return ErrConflict
		}
	} else if !slices.Equal(current.PortSets, preflight.PortSets) {
		return ErrConflict
	}
	ports, err := normalizePortSpec(plan.Settings.Ports)
	if err != nil || ports != preflight.Config.PortSpec() {
		return ErrConflict
	}
	return nil
}
