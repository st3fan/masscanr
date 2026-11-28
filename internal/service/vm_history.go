package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
)

const vmHistoryPath = "/v1/vm-history"

// VMHistoryEntry describes one physical provider instance recorded for a run.
type VMHistoryEntry struct {
	ID           string     `json:"id"`
	RunID        string     `json:"run_id"`
	InstanceID   string     `json:"instance_id"`
	IP           string     `json:"ip"`
	Provider     string     `json:"provider"`
	Region       string     `json:"region"`
	InstanceType string     `json:"instance_type"`
	Image        string     `json:"image"`
	Slot         *int       `json:"slot"`
	State        string     `json:"state"`
	Cleanup      string     `json:"cleanup"`
	FirstSeenAt  *time.Time `json:"first_seen_at"`
	LastSeenAt   *time.Time `json:"last_seen_at"`
	sortAt       time.Time
}

type vmHistoryCursor struct {
	At         time.Time
	RunID      string
	InstanceID string
}

func parseVMHistoryCursor(s string) (vmHistoryCursor, error) {
	if s == "" {
		return vmHistoryCursor{}, nil
	}
	var cursor vmHistoryCursor
	if len(s) > 2048 {
		return cursor, fmt.Errorf("invalid VM history cursor")
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &cursor) != nil || cursor.RunID == "" || cursor.InstanceID == "" ||
		strings.ContainsRune(cursor.RunID, 0) || strings.ContainsRune(cursor.InstanceID, 0) {
		return cursor, fmt.Errorf("invalid VM history cursor")
	}
	return cursor, nil
}

func (entry VMHistoryEntry) cursor() (string, error) {
	b, err := json.Marshal(vmHistoryCursor{entry.sortAt, entry.RunID, entry.InstanceID})
	return base64.RawURLEncoding.EncodeToString(b), err
}

func (s *Store) listVMHistory(ctx context.Context, after vmHistoryCursor, limit int) ([]VMHistoryEntry, error) {
	// A physical worker row takes precedence over imported evidence for its
	// lifecycle. Page by stable keys before looking up run metadata.
	rows, err := s.Pool.Query(ctx, `
WITH workers AS (
    SELECT run_id, instance_id, slot, ip, state, cleanup, created_at AS first_seen_at,
           updated_at AS last_seen_at, created_at AS sort_at
    FROM masscanr.run_workers
    UNION ALL
    SELECT e.run_id, e.instance_id, e.slot, e.ip, e.state, e.cleanup, e.first_seen_at, e.last_seen_at, e.sort_at
    FROM masscanr.vm_history_evidence e
    WHERE NOT EXISTS (
        SELECT 1 FROM masscanr.run_workers w WHERE (w.run_id, w.instance_id) = (e.run_id, e.instance_id)
    )
), page AS (
    SELECT * FROM workers
    WHERE ($1 = '' OR (sort_at, run_id, instance_id) < ($2, $1, $3))
    ORDER BY sort_at DESC, run_id DESC, instance_id DESC
    LIMIT $4
)
SELECT p.run_id, p.instance_id, p.slot, p.ip, p.state, p.cleanup, p.first_seen_at, p.last_seen_at, p.sort_at,
       COALESCE(NULLIF(r.data #>> '{preflight,config,Provider}', ''), 'vultr'),
       COALESCE(r.data #>> '{preflight,config,Region}', ''),
       COALESCE(r.data #>> '{preflight,config,InstanceType}', ''),
       COALESCE(r.data #>> '{preflight,config,Image}', ''),
       COALESCE(e.ip, ''), r.data->'worker_snapshots'
FROM page p
JOIN masscanr.runs r ON r.id = p.run_id
LEFT JOIN masscanr.vm_history_evidence e ON (e.run_id, e.instance_id) = (p.run_id, p.instance_id)
ORDER BY p.sort_at DESC, p.run_id DESC, p.instance_id DESC`, after.RunID, after.At, after.InstanceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []VMHistoryEntry
	for rows.Next() {
		var entry VMHistoryEntry
		var recoveredIP string
		var snapshots map[string]vmHistorySnapshot
		err = rows.Scan(&entry.RunID, &entry.InstanceID, &entry.Slot, &entry.IP, &entry.State, &entry.Cleanup,
			&entry.FirstSeenAt, &entry.LastSeenAt, &entry.sortAt, &entry.Provider, &entry.Region,
			&entry.InstanceType, &entry.Image, &recoveredIP, &snapshots)
		if err != nil {
			return nil, err
		}
		entry.ID = entry.RunID + "/" + entry.InstanceID
		entry.IP = observedWorkerIP(entry.IP)
		if entry.IP == "" {
			entry.IP = observedWorkerIP(recoveredIP)
		}
		if entry.IP == "" {
			entry.IP = vmHistorySnapshotIP(snapshots, entry.InstanceID)
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (m *Manager) listVMHistory(c fiber.Ctx) error {
	limit, err := resourceLimit(c)
	if err != nil {
		return bad(c, err)
	}
	after, err := parseVMHistoryCursor(c.Query("after"))
	if err != nil {
		return bad(c, err)
	}
	entries, err := m.Store.listVMHistory(c.Context(), after, limit+1)
	if err != nil {
		return problem(c, err)
	}
	links := map[string]string{"self": string(c.Request().URI().RequestURI())}
	if len(entries) > limit {
		entries = entries[:limit]
		cursor, err := entries[limit-1].cursor()
		if err != nil {
			return problem(c, err)
		}
		q := url.Values{"limit": {strconv.Itoa(limit)}, "after": {cursor}}
		links["next"] = vmHistoryPath + "?" + q.Encode()
	}
	data := make([]jsonAPIResource, 0, len(entries))
	for _, entry := range entries {
		resource, err := makeResource("vm-history", entry)
		if err != nil {
			return problem(c, err)
		}
		data = append(data, resource)
	}
	c.Set("Cache-Control", "no-store")
	return sendJSONAPI(c, 200, map[string]any{"data": data, "links": links})
}
