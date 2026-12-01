package service

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/st3fan/masscanr/internal/scan"
)

// Claims survive scan-result replay and remain incomplete if execution stops
// before an observation commits. The epoch fences callbacks after recovery.
func (sink postgresResultSink) ClaimBanners(ctx context.Context, epoch int64, limit int, endpoints []netip.AddrPort) ([]netip.AddrPort, bool, error) {
	if limit < 1 || limit > scan.MaxBannerEndpoints {
		return nil, false, fmt.Errorf("invalid banner discovery budget")
	}
	var claimed []netip.AddrPort
	var count int
	err := sink.store.tx(ctx, func(tx pgx.Tx) error {
		var stopped bool
		var frozenLimit int
		if err := tx.QueryRow(ctx, `SELECT stop,COALESCE((data->'preflight'->'config'->>'BannerEndpointLimit')::int,0)
FROM masscanr.runs WHERE id=$1 AND target_id=$2 AND active AND execution_epoch=$3 FOR UPDATE`,
			sink.runID, sink.targetID, epoch).Scan(&stopped, &frozenLimit); err != nil {
			return err
		}
		if stopped {
			return context.Canceled
		}
		if frozenLimit != limit {
			return ErrConflict
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM masscanr.banner_observations WHERE run_id=$1`, sink.runID).Scan(&count); err != nil {
			return err
		}
		pending := scan.BannerDiscovery{State: "incomplete", ObservedAt: time.Now().UTC()}
		for _, endpoint := range endpoints {
			if count >= limit {
				break
			}
			inserted, err := tx.Exec(ctx, `INSERT INTO masscanr.banner_observations(run_id,ip,port,data)
SELECT run_id,ip,port,$5 FROM masscanr.scan_results
WHERE run_id=$1 AND target_id=$2 AND ip=$3::inet AND port=$4 AND protocol='tcp'
ON CONFLICT DO NOTHING`, sink.runID, sink.targetID, endpoint.Addr().String(), int(endpoint.Port()), pending)
			if err != nil {
				return err
			}
			if inserted.RowsAffected() == 1 {
				count++
				claimed = append(claimed, endpoint)
			}
		}
		return nil
	})
	return claimed, count >= limit, err
}

func (sink postgresResultSink) WriteBanners(ctx context.Context, epoch int64, observations map[netip.AddrPort]scan.BannerDiscovery) error {
	return sink.store.tx(ctx, func(tx pgx.Tx) error {
		if err := checkShardEpoch(ctx, tx, sink.runID, epoch); err != nil {
			return err
		}
		for endpoint, observation := range observations {
			if _, err := tx.Exec(ctx, `UPDATE masscanr.banner_observations SET data=$4 WHERE run_id=$1 AND ip=$2::inet AND port=$3`,
				sink.runID, endpoint.Addr().String(), int(endpoint.Port()), observation); err != nil {
				return err
			}
		}
		return nil
	})
}
