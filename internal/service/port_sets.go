package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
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

// Resolve the requested set within the plan write transaction. Legacy inline
// edits get a separate set so they cannot change another plan's scope.
func bindPlanPortSet(ctx context.Context, tx pgx.Tx, plan *ScanPlan, previous *ScanPlan, selectedID string, inline bool) error {
	if selectedID != "" {
		set, err := readPortSet(ctx, tx, selectedID)
		if err != nil {
			return err
		}
		if set.ArchivedAt != nil {
			return ErrConflict
		}
		plan.PortSetID, plan.Settings.Ports = set.ID, set.Ports
		return nil
	}
	if previous != nil && !inline {
		plan.PortSetID, plan.Settings.Ports = previous.PortSetID, previous.Settings.Ports
		return nil
	}
	ports, err := normalizePortSpec(plan.Settings.Ports)
	if err != nil {
		return err
	}
	if previous != nil {
		prior, err := normalizePortSpec(previous.Settings.Ports)
		if err != nil {
			return err
		}
		if ports == prior {
			plan.PortSetID, plan.Settings.Ports = previous.PortSetID, previous.Settings.Ports
			return nil
		}
	}
	set := newPortSet(plan.Name, ports, plan.UpdatedAt)
	if err = insertPortSet(ctx, tx, set); err != nil {
		return err
	}
	plan.PortSetID, plan.Settings.Ports = set.ID, set.Ports
	return nil
}

func validateFrozenPortSet(ctx context.Context, tx pgx.Tx, portSetID string, preflight Plan) error {
	if preflight.PortSetID != portSetID {
		return ErrConflict
	}
	set, err := readPortSet(ctx, tx, portSetID)
	if err != nil {
		return err
	}
	if set.ArchivedAt != nil || set.Revision != preflight.PortSetRevision {
		return ErrConflict
	}
	return nil
}
