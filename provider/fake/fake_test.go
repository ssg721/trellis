package fake_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/fake"
	"github.com/ssg721/trellis/provider/httpapi"
	"github.com/ssg721/trellis/provider/providertest"
)

// newDB creates an empty database on TRELLIS_TEST_DB_URL's server, dropped
// when the test ends.
func newDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	base := os.Getenv("TRELLIS_TEST_DB_URL")
	if base == "" {
		t.Skip("TRELLIS_TEST_DB_URL is not set; skipping a database test")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := "fake_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(ctx, "create database "+name); err != nil {
		t.Fatal(err)
	}
	cfg := admin.Config()
	cfg.ConnConfig.Database = name
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Close()
		_, _ = admin.Exec(ctx, "drop database if exists "+name+" with (force)")
		admin.Close()
	})
	return db
}

func newFake(t *testing.T, db *pgxpool.Pool, opts fake.Options) *fake.Provider {
	t.Helper()
	p, err := fake.New(context.Background(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The contract holds built in and over HTTP, and when creating takes a while.
func TestContract(t *testing.T) {
	db := newDB(t)
	quick, slow := newFake(t, db, fake.Options{}), newFake(t, db, fake.Options{CreateTakes: 300 * time.Millisecond})
	srv := httptest.NewServer(httpapi.Handler(slow))
	defer srv.Close()
	for name, p := range map[string]provider.Provider{"built in": quick, "slow": slow, "over HTTP": httpapi.NewClient(srv.URL)} {
		t.Run(name, func(t *testing.T) {
			providertest.Contract(t, p, "Fake::Bucket", map[string]any{"account": "1"}, func(version int) map[string]any {
				return map[string]any{"Days": version}
			})
		})
	}
}

// Programs that start together both find the tables.
func TestStartTogether(t *testing.T) {
	db, errs := newDB(t), make(chan error)
	for range 4 {
		go func() { _, err := fake.New(context.Background(), db, fake.Options{}); errs <- err }()
	}
	for range 4 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

func TestFaultsAndExactNumbers(t *testing.T) {
	ctx, db := context.Background(), newDB(t)
	p := newFake(t, db, fake.Options{})
	req := provider.Request{NodeID: uuid.New(), Type: "Fake::Bucket", Token: "t",
		Properties: map[string]any{"Big": json.Number("12345678901234567890.5")}}
	if _, err := db.Exec(ctx, `insert into fake_cloud.faults (node_id, class, code, remaining) values ($1, 'action_required', 'QUOTA', 1)`, req.NodeID); err != nil {
		t.Fatal(err)
	}
	var pe *provider.Error
	if _, err := p.Apply(ctx, req); !errors.As(err, &pe) || pe.Class != provider.ActionRequired || pe.Code != "QUOTA" {
		t.Fatalf("want the planted fault, got %v", err)
	}
	res, err := p.Apply(ctx, req) // the fault is spent
	if err != nil || res.Outputs["Big"] != json.Number("12345678901234567890.5") {
		t.Errorf("want every digit kept: %+v %v", res, err)
	}
}
