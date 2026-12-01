package service

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// domainSchema is initialized only on a fresh development database. Earlier
// databases are deliberately unsupported; no backfill is performed.
const domainSchema = `
CREATE TABLE IF NOT EXISTS masscanr.targets (
    id text PRIMARY KEY,
    name text NOT NULL CHECK (length(trim(name)) > 0),
    revision bigint NOT NULL CHECK (revision > 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz
);
CREATE UNIQUE INDEX IF NOT EXISTS targets_name_unique ON masscanr.targets (lower(btrim(name)));
CREATE TABLE IF NOT EXISTS masscanr.target_entries (
    id text PRIMARY KEY,
    target_id text NOT NULL REFERENCES masscanr.targets(id),
    position integer NOT NULL CHECK (position >= 0),
    kind text NOT NULL CHECK (kind IN ('ip', 'cidr', 'as')),
    selector text NOT NULL CHECK (length(selector) > 0),
    input text NOT NULL CHECK (length(input) > 0),
    UNIQUE (target_id, position),
    UNIQUE (target_id, selector)
);
CREATE INDEX IF NOT EXISTS target_entries_order ON masscanr.target_entries(target_id, position);
CREATE TABLE IF NOT EXISTS masscanr.exclusions (
    id text PRIMARY KEY,
    name text NOT NULL CHECK (length(trim(name)) > 0),
    revision bigint NOT NULL CHECK (revision > 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz
);
CREATE UNIQUE INDEX IF NOT EXISTS exclusions_name_unique ON masscanr.exclusions (lower(btrim(name)));
CREATE TABLE IF NOT EXISTS masscanr.exclusion_entries (
    id text PRIMARY KEY,
    exclusion_id text NOT NULL REFERENCES masscanr.exclusions(id),
    position integer NOT NULL CHECK (position >= 0),
    kind text NOT NULL CHECK (kind IN ('ip', 'cidr')),
    selector text NOT NULL CHECK (length(selector) > 0),
    input text NOT NULL CHECK (length(input) > 0),
    UNIQUE (exclusion_id, position),
    UNIQUE (exclusion_id, selector)
);
CREATE INDEX IF NOT EXISTS exclusion_entries_order ON masscanr.exclusion_entries(exclusion_id, position);
CREATE TABLE IF NOT EXISTS masscanr.port_sets (
    id text PRIMARY KEY,
    name text NOT NULL CHECK (length(trim(name)) > 0),
    ports text NOT NULL CHECK (length(trim(ports)) > 0),
    revision bigint NOT NULL CHECK (revision > 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz
);
CREATE TABLE IF NOT EXISTS masscanr.scan_plans (
    id text PRIMARY KEY,
    target_id text NOT NULL REFERENCES masscanr.targets(id),
    name text NOT NULL CHECK (length(trim(name)) > 0),
    revision bigint NOT NULL CHECK (revision > 0),
    provider text NOT NULL CHECK (provider IN ('vultr', 'digitalocean')),
    settings jsonb NOT NULL CHECK (jsonb_typeof(settings) = 'object'),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    archived_at timestamptz
);
CREATE INDEX IF NOT EXISTS scan_plans_target ON masscanr.scan_plans(target_id, id);
CREATE TABLE IF NOT EXISTS masscanr.scan_plan_port_sets (
    scan_plan_id text NOT NULL REFERENCES masscanr.scan_plans(id),
    port_set_id text NOT NULL REFERENCES masscanr.port_sets(id),
    PRIMARY KEY (scan_plan_id, port_set_id)
);
CREATE INDEX IF NOT EXISTS scan_plan_port_sets_set ON masscanr.scan_plan_port_sets(port_set_id, scan_plan_id);
CREATE TABLE IF NOT EXISTS masscanr.scan_plan_exclusions (
    scan_plan_id text NOT NULL REFERENCES masscanr.scan_plans(id),
    exclusion_id text NOT NULL REFERENCES masscanr.exclusions(id),
    position integer NOT NULL CHECK (position >= 0),
    PRIMARY KEY (scan_plan_id, exclusion_id),
    UNIQUE (scan_plan_id, position)
);
CREATE INDEX IF NOT EXISTS scan_plan_exclusions_exclusion ON masscanr.scan_plan_exclusions(exclusion_id, scan_plan_id);
CREATE TABLE IF NOT EXISTS masscanr.scan_preflights (
    id text PRIMARY KEY,
    target_id text NOT NULL REFERENCES masscanr.targets(id),
    scan_plan_id text NOT NULL REFERENCES masscanr.scan_plans(id),
    target_revision bigint NOT NULL CHECK (target_revision > 0),
    scan_plan_revision bigint NOT NULL CHECK (scan_plan_revision > 0),
    expires_at timestamptz NOT NULL,
    data jsonb NOT NULL CHECK (jsonb_typeof(data) = 'object')
);
CREATE INDEX IF NOT EXISTS scan_preflights_plan ON masscanr.scan_preflights(scan_plan_id, expires_at);
CREATE TABLE IF NOT EXISTS masscanr.runs (
    id text PRIMARY KEY,
    target_id text NOT NULL REFERENCES masscanr.targets(id),
    scan_plan_id text NOT NULL REFERENCES masscanr.scan_plans(id),
    request_key text NOT NULL UNIQUE,
    active boolean NOT NULL DEFAULT true,
    attempted boolean NOT NULL DEFAULT false,
    workflow_id text NOT NULL DEFAULT '',
    stop boolean NOT NULL DEFAULT false,
    result_checkpoint bigint NOT NULL DEFAULT 0 CHECK (result_checkpoint >= 0),
    result_state text NOT NULL DEFAULT 'none' CHECK (result_state IN ('none', 'live', 'partial', 'complete', 'error')),
    shard_count bigint NOT NULL DEFAULT 0 CHECK (shard_count >= 0),
    requested_workers integer NOT NULL DEFAULT 0 CHECK (requested_workers >= 0),
    effective_workers integer NOT NULL DEFAULT 0 CHECK (effective_workers >= 0),
    completed_shards bigint NOT NULL DEFAULT 0 CHECK (completed_shards >= 0),
    execution_epoch bigint NOT NULL DEFAULT 0 CHECK (execution_epoch >= 0),
    data jsonb NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS one_active_run ON masscanr.runs(active) WHERE active;
CREATE INDEX IF NOT EXISTS runs_target ON masscanr.runs(target_id, id);
CREATE INDEX IF NOT EXISTS runs_scan_plan ON masscanr.runs(scan_plan_id, id);
ALTER TABLE masscanr.runs ADD COLUMN IF NOT EXISTS vm_history_retry_at timestamptz NOT NULL DEFAULT '-infinity';
CREATE INDEX IF NOT EXISTS vm_history_import_queue ON masscanr.runs(vm_history_retry_at, id)
    WHERE NOT active AND vm_history_retry_at <> 'infinity';
CREATE TABLE IF NOT EXISTS masscanr.run_worker_slots (
    run_id text NOT NULL REFERENCES masscanr.runs(id),
    slot integer NOT NULL CHECK (slot > 0),
    assigned_shards bigint NOT NULL CHECK (assigned_shards > 0),
    completed_shards bigint NOT NULL DEFAULT 0 CHECK (completed_shards >= 0),
    next_shard bigint NOT NULL CHECK (next_shard > 0),
    current_instance_id text,
    state text NOT NULL DEFAULT 'pending',
    PRIMARY KEY (run_id, slot)
);
CREATE TABLE IF NOT EXISTS masscanr.run_workers (
    run_id text NOT NULL REFERENCES masscanr.runs(id),
    instance_id text NOT NULL,
    slot integer NOT NULL,
    ip text NOT NULL DEFAULT '',
    state text NOT NULL,
    cleanup text NOT NULL DEFAULT 'pending',
    detail text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (run_id, instance_id),
    FOREIGN KEY (run_id, slot) REFERENCES masscanr.run_worker_slots(run_id, slot)
);
CREATE INDEX IF NOT EXISTS run_workers_slot ON masscanr.run_workers(run_id, slot, created_at);
CREATE INDEX IF NOT EXISTS run_workers_history ON masscanr.run_workers(created_at DESC, run_id DESC, instance_id DESC);
CREATE TABLE IF NOT EXISTS masscanr.vm_history_evidence (
    run_id text NOT NULL REFERENCES masscanr.runs(id),
    instance_id text NOT NULL,
    slot integer,
    ip text NOT NULL,
    state text NOT NULL,
    cleanup text NOT NULL,
    first_seen_at timestamptz,
    last_seen_at timestamptz,
    sort_at timestamptz NOT NULL,
    PRIMARY KEY (run_id, instance_id)
);
CREATE INDEX IF NOT EXISTS vm_history_evidence_order ON masscanr.vm_history_evidence(sort_at DESC, run_id DESC, instance_id DESC);
CREATE TABLE IF NOT EXISTS masscanr.run_shards (
    run_id text NOT NULL REFERENCES masscanr.runs(id),
    shard_index bigint NOT NULL CHECK (shard_index > 0),
    slot integer NOT NULL,
    state text NOT NULL CHECK (state IN ('running', 'failed', 'completed')),
    attempts integer NOT NULL CHECK (attempts BETWEEN 1 AND 3),
    current_instance_id text NOT NULL,
    progress_percent double precision,
    progress_at timestamptz,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (run_id, shard_index),
    FOREIGN KEY (run_id, slot) REFERENCES masscanr.run_worker_slots(run_id, slot)
);
CREATE INDEX IF NOT EXISTS run_shards_slot ON masscanr.run_shards(run_id, slot, shard_index);
CREATE TABLE IF NOT EXISTS masscanr.run_shard_attempts (
    run_id text NOT NULL,
    shard_index bigint NOT NULL,
    attempt integer NOT NULL CHECK (attempt BETWEEN 1 AND 3),
    instance_id text NOT NULL,
    state text NOT NULL CHECK (state IN ('running', 'failed', 'completed')),
    detail text NOT NULL DEFAULT '',
    journal_seq bigint NOT NULL DEFAULT 0 CHECK (journal_seq >= 0),
    started_at timestamptz NOT NULL,
    finished_at timestamptz,
    PRIMARY KEY (run_id, shard_index, attempt),
    FOREIGN KEY (run_id, shard_index) REFERENCES masscanr.run_shards(run_id, shard_index),
    FOREIGN KEY (run_id, instance_id) REFERENCES masscanr.run_workers(run_id, instance_id)
);
CREATE TABLE IF NOT EXISTS masscanr.scan_results (
    run_id text NOT NULL REFERENCES masscanr.runs(id),
    target_id text NOT NULL REFERENCES masscanr.targets(id),
    ip inet NOT NULL CHECK (family(ip) = 4),
    port integer NOT NULL CHECK (port BETWEEN 0 AND 65535),
    protocol text NOT NULL CHECK (protocol = 'tcp'),
    first_seen numeric(20,0) NOT NULL CHECK (first_seen >= 0),
    last_seen numeric(20,0) NOT NULL CHECK (last_seen >= first_seen),
    observations numeric(20,0) NOT NULL CHECK (observations >= 1),
    selector text NOT NULL DEFAULT '',
    origin_prefix text NOT NULL DEFAULT '',
    PRIMARY KEY (run_id, ip, port, protocol)
);
CREATE INDEX IF NOT EXISTS scan_results_target_ip_port ON masscanr.scan_results(target_id, ip, port);
CREATE INDEX IF NOT EXISTS scan_results_ip_port ON masscanr.scan_results(ip, port);
CREATE TABLE IF NOT EXISTS masscanr.banner_observations (
    run_id text NOT NULL REFERENCES masscanr.runs(id),
    ip inet NOT NULL CHECK (family(ip) = 4),
    port integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    data jsonb NOT NULL CHECK (jsonb_typeof(data) = 'object'),
    PRIMARY KEY (run_id, ip, port)
);
`

func initDomainSchema(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, domainSchema)
	return err
}

func migratePlanPortSets(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `
ALTER TABLE masscanr.scan_plans ADD COLUMN IF NOT EXISTS port_set_id text REFERENCES masscanr.port_sets(id);
WITH legacy AS MATERIALIZED (
    SELECT id AS plan_id, gen_random_uuid()::text AS set_id, name,
           settings->>'ports' AS ports, created_at, updated_at
    FROM masscanr.scan_plans WHERE port_set_id IS NULL
), copied AS (
    INSERT INTO masscanr.port_sets(id,name,ports,revision,created_at,updated_at)
    SELECT set_id,name,ports,1,created_at,updated_at FROM legacy RETURNING id
)
UPDATE masscanr.scan_plans p SET port_set_id = legacy.set_id
FROM legacy JOIN copied ON copied.id = legacy.set_id WHERE p.id = legacy.plan_id;
ALTER TABLE masscanr.scan_plans ALTER COLUMN port_set_id SET NOT NULL;
CREATE INDEX IF NOT EXISTS scan_plans_port_set ON masscanr.scan_plans(port_set_id);
UPDATE masscanr.version SET version=10;`)
	return err
}

func migratePlanPortSetSelections(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `
INSERT INTO masscanr.scan_plan_port_sets(scan_plan_id,port_set_id)
SELECT id,port_set_id FROM masscanr.scan_plans;
ALTER TABLE masscanr.scan_plans DROP COLUMN port_set_id;
UPDATE masscanr.version SET version=11;`)
	return err
}
