package service

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	developmentWebPorts      = "80,443"
	developmentSSHPorts      = "22"
	developmentDatabasePorts = "1433,1521,3306,5432,5984,6379,9042,9200,27017"
	developmentHomeScope     = "192.168.0.0/16"
)

// Seed active plans and targets for dashboard testing. Sample targets are
// explicitly marked so their example CIDRs cannot enter live execution.
func seedDevelopmentData(ctx context.Context, tx pgx.Tx) error {
	now := time.Now().UTC()
	web := newPortSet("Web", developmentWebPorts, now)
	ssh := newPortSet("SSH", developmentSSHPorts, now)
	databases := newPortSet("Databases", developmentDatabasePorts, now)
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
			CreatedAt: now, UpdatedAt: now, Sample: true}
		if err = insertTarget(ctx, tx, target); err != nil {
			return err
		}
		settings := DefaultScanPlanSettings()
		settings.Workers = 1
		plan := ScanPlan{ID: newID(), TargetID: target.ID, Name: fixture.plan, Revision: 1, Settings: settings,
			CreatedAt: now, UpdatedAt: now}
		slices.SortFunc(fixture.portSets, func(a, b PortSet) int { return strings.Compare(a.ID, b.ID) })
		if err = plan.setPortSets(fixture.portSets); err != nil {
			return err
		}
		if err = insertScanPlan(ctx, tx, plan); err != nil {
			return err
		}
	}
	return nil
}
