package controller

import (
	"context"
	"net/netip"
	"slices"
	"sync/atomic"
	"time"

	"github.com/st3fan/masscanr/internal/cloud"
	"github.com/st3fan/masscanr/internal/scan"
)

// BannerSink reserves observed endpoints durably before a worker probes them.
type BannerSink interface {
	ClaimBanners(context.Context, int64, int, []netip.AddrPort) ([]netip.AddrPort, bool, error)
	WriteBanners(context.Context, int64, map[netip.AddrPort]scan.BannerDiscovery) error
}

type bannerProber interface {
	DiscoverBanners(context.Context, cloud.Worker, []netip.AddrPort) (map[netip.AddrPort][]scan.BannerEvidence, error)
}

type bannerDiscovery struct {
	sink      BannerSink
	runner    bannerProber
	epoch     int64
	limit     int
	slots     chan struct{}
	exhausted atomic.Bool
}

func newBannerDiscovery(runner any, sink ResultSink, epoch int64, limit int) *bannerDiscovery {
	store, ok := sink.(BannerSink)
	if limit == 0 || !ok {
		return nil
	}
	prober, _ := runner.(bannerProber)
	return &bannerDiscovery{sink: store, runner: prober, epoch: epoch, limit: limit, slots: make(chan struct{}, 2)}
}

func (b *bannerDiscovery) candidate(candidates []netip.AddrPort, finding scan.Finding) []netip.AddrPort {
	if b.exhausted.Load() || finding.Port == 0 || len(candidates) == b.limit {
		return candidates
	}
	endpoint := netip.AddrPortFrom(finding.Address, finding.Port)
	if !slices.Contains(candidates, endpoint) {
		return append(candidates, endpoint)
	}
	return candidates
}

func (b *bannerDiscovery) probe(ctx context.Context, worker cloud.Worker, candidates []netip.AddrPort, started func()) {
	select {
	case b.slots <- struct{}{}:
		defer func() { <-b.slots }()
	case <-ctx.Done():
		return
	}
	if b.exhausted.Load() || ctx.Err() != nil {
		return
	}
	claimed, full, err := b.sink.ClaimBanners(ctx, b.epoch, b.limit, candidates)
	if err != nil {
		return
	}
	if full {
		b.exhausted.Store(true)
	}
	if len(claimed) == 0 || b.runner == nil {
		return
	}
	started()
	// A stalled probe cannot hold a temporary worker indefinitely.
	probeCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	evidence, err := b.runner.DiscoverBanners(probeCtx, worker, claimed)
	cancel()
	observations := make(map[netip.AddrPort]scan.BannerDiscovery, len(claimed))
	now := time.Now().UTC()
	for _, endpoint := range claimed {
		items := evidence[endpoint]
		state := "unidentified"
		switch {
		case err != nil:
			state = "incomplete"
		case len(items) > 0:
			state = "identified"
		}
		observations[endpoint] = scan.BannerDiscovery{State: state, ObservedAt: now, Evidence: items}
	}
	saveCtx, stopSave := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stopSave()
	// A failed write leaves the durable claims incomplete for inspection.
	_ = b.sink.WriteBanners(saveCtx, b.epoch, observations)
}
