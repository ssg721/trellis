// Package fake is a provider with a pretend cloud, for development and
// tests. It follows the same contract as a real one: it finds a resource by
// its node_id tag before creating one, so a retried call never makes a
// second. Its cloud is two tables of its own (schema.sql).
package fake

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ssg721/trellis/provider"
)

// Schema creates the fake provider's tables where they're missing.
//
//go:embed schema.sql
var Schema string

// DB is a pgx pool.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Options make the fake cloud behave badly on purpose.
type Options struct {
	// CreateTakes is how long a new resource stays in progress.
	CreateTakes time.Duration
	// StallAfterCreate makes a call sleep after the resource exists and
	// before it answers, like a crash between the two.
	StallAfterCreate time.Duration
}

// OptionsFromEnv reads Options from TRELLIS_FAKE_CREATE_TAKES and
// TRELLIS_FAKE_STALL_AFTER_CREATE, durations such as 30s.
func OptionsFromEnv() (Options, error) {
	var opts Options
	for name, to := range map[string]*time.Duration{
		"TRELLIS_FAKE_CREATE_TAKES":       &opts.CreateTakes,
		"TRELLIS_FAKE_STALL_AFTER_CREATE": &opts.StallAfterCreate,
	} {
		if s := os.Getenv(name); s != "" {
			d, err := time.ParseDuration(s)
			if err != nil {
				return Options{}, fmt.Errorf("%s: %w", name, err)
			}
			*to = d
		}
	}
	return opts, nil
}

// Provider is the fake provider.
type Provider struct {
	db   DB
	opts Options
}

var _ provider.Provider = (*Provider)(nil)

// New returns a fake provider that keeps its cloud in db, making its tables
// if they're missing.
func New(ctx context.Context, db DB, opts Options) (*Provider, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }() // a no-op once committed
	// One at a time: "if not exists" alone fails when two programs start together.
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext('fake_cloud'))"); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, Schema); err != nil {
		return nil, fmt.Errorf("create the fake cloud's tables: %w", err)
	}
	return &Provider{db: db, opts: opts}, tx.Commit(ctx)
}

// Apply creates or updates the resource tagged with this node_id.
func (p *Provider) Apply(ctx context.Context, req provider.Request) (provider.Result, error) {
	if err := p.fault(ctx, req, "apply"); err != nil {
		return provider.Result{}, err
	}
	// Look for it first: an earlier call may have made it.
	found, err := p.find(ctx, req.NodeID)
	if errors.Is(err, provider.ErrNotFound) && req.Operation != provider.OpUpdate {
		return p.create(ctx, req)
	}
	if err != nil || found.InProgress {
		return found, err
	}
	return scan(p.db.QueryRow(ctx, `
		update fake_cloud.resources
		set properties = $2, outputs = $3, last_token = $4, updated_at = now()
		where node_id = $1
		returning external_id, outputs, false`,
		req.NodeID, object(req.Properties), outputs(req, found.ExternalID), req.Token))
}

func (p *Provider) create(ctx context.Context, req provider.Request) (provider.Result, error) {
	id := "fake-" + uuid.NewString()
	res, err := scan(p.db.QueryRow(ctx, `
		insert into fake_cloud.resources (external_id, node_id, type, target, properties, outputs, create_token, last_token, ready_at)
		values ($1, $2, $3, $4, $5, $6, $7, $7, now() + $8::interval)
		on conflict (node_id) do nothing
		returning external_id, outputs, ready_at > now()`,
		id, req.NodeID, req.Type, object(req.Target), object(req.Properties), outputs(req, id), req.Token, p.opts.CreateTakes))
	if errors.Is(err, provider.ErrNotFound) { // a call at the same moment made it: same tag, same resource
		return p.Apply(ctx, req)
	}
	if err != nil {
		return provider.Result{}, err
	}
	if p.opts.StallAfterCreate > 0 {
		select {
		case <-time.After(p.opts.StallAfterCreate):
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
	}
	return res, nil
}

// Read returns what the cloud holds for this node_id.
func (p *Provider) Read(ctx context.Context, req provider.Request) (provider.Result, error) {
	if err := p.fault(ctx, req, "read"); err != nil {
		return provider.Result{}, err
	}
	res, err := p.find(ctx, req.NodeID)
	res.InProgress = false
	return res, err
}

// Delete removes the resource tagged with this node_id.
func (p *Provider) Delete(ctx context.Context, req provider.Request) (provider.Result, error) {
	if err := p.fault(ctx, req, "delete"); err != nil {
		return provider.Result{}, err
	}
	_, err := scan(p.db.QueryRow(ctx, `
		delete from fake_cloud.resources where node_id = $1
		returning external_id, outputs, false`, req.NodeID))
	if errors.Is(err, provider.ErrNotFound) {
		err = nil // already gone
	}
	return provider.Result{}, err
}

func (p *Provider) find(ctx context.Context, node uuid.UUID) (provider.Result, error) {
	return scan(p.db.QueryRow(ctx, `
		select external_id, outputs, ready_at > now() from fake_cloud.resources where node_id = $1`, node))
}

// fault returns the error of the first fault that matches this call, spent
// by one. It runs before the cloud is touched. A fault with no operation
// fails everything but reads, which fail only when named.
func (p *Provider) fault(ctx context.Context, req provider.Request, op string) error {
	var e provider.Error
	err := p.db.QueryRow(ctx, `
		update fake_cloud.faults
		set remaining = remaining - 1
		where id = (
		    select id from fake_cloud.faults
		    where (type = $1 or node_id = $2) and (remaining is null or remaining > 0)
		      and (operation = $3 or (operation is null and $3 <> 'read'))
		    order by id
		    limit 1
		    for update)
		returning class, code, message`, req.Type, req.NodeID, op).Scan(&e.Class, &e.Code, &e.Message)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &e
}

// scan reads external_id, outputs and whether it is in progress. No row is
// ErrNotFound.
func scan(row pgx.Row) (provider.Result, error) {
	var res provider.Result
	var raw []byte
	err := row.Scan(&res.ExternalID, &raw, &res.InProgress)
	if errors.Is(err, pgx.ErrNoRows) {
		return provider.Result{}, provider.ErrNotFound
	}
	if err != nil {
		return provider.Result{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return res, dec.Decode(&res.Outputs)
}

// outputs are what a fake resource reports: its properties, an ARN and its id.
func outputs(req provider.Request, id string) map[string]any {
	out := object(maps.Clone(req.Properties))
	out["Arn"] = "arn:fake:" + req.Type + ":" + id
	out["Id"] = id
	if req.Type == "AWS::EC2::VPCEndpoint" { // as the AWS provider gives them
		out["DnsName"], out["DnsHostedZoneId"] = "vpce-"+id+".fake", "ZFAKEENDPOINTS"
	}
	return out
}

// object stores a missing map as {}, not null.
func object(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
