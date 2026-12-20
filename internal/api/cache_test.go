package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ssg721/trellis/internal/catalog"
	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/internal/store"
	"github.com/ssg721/trellis/internal/testdb"
)

// countingDB counts the definition reads that go to Postgres.
type countingDB struct {
	DB
	reads atomic.Int32
}

func (c *countingDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "name: GetDefinitionVersion ") {
		c.reads.Add(1)
	}
	return c.DB.QueryRow(ctx, sql, args...)
}

// noCompiler commits nothing, leaving compiles to trellis-compiler.
type noCompiler struct{}

func (noCompiler) Commit(context.Context, store.DBTX, uuid.UUID) error { return nil }

func (noCompiler) CommitLocked(context.Context, store.DBTX, uuid.UUID) error { return nil }

func (noCompiler) Hold(context.Context, store.DBTX, uuid.UUID, *core.CompileError) error { return nil }

// Listing many intents of one version reads its definition once, and later
// requests not at all.
func TestDefinitionReadOncePerVersion(t *testing.T) {
	ctx := context.Background()
	_, pool := testdb.New(t)
	src, err := os.ReadFile(filepath.Join("..", "..", "test", "intents", "s3-bucket.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	_, pub, err := core.LoadTemplate("s3-bucket.yaml", src, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Publish(ctx, pool, pub); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)

	writer := NewServer(pool, noCompiler{}, log)
	v := Version(2)
	for i := range 5 {
		resp, err := writer.CreateIntent(ctx, CreateIntentRequestObject{Body: &CreateIntentRequest{
			Definition: "s3-bucket", Version: &v, Team: "payments", Name: fmt.Sprintf("logs-%d", i),
			Vars: json.RawMessage(`{"retention_days": 30, "kms_key": "vault:k"}`),
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := resp.(CreateIntent202JSONResponse); !ok {
			t.Fatalf("create %d: %T", i, resp)
		}
	}

	// A new process: nothing cached.
	db := &countingDB{DB: pool}
	s := NewServer(db, noCompiler{}, log)
	resp, err := s.ListIntents(ctx, ListIntentsRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	list, ok := resp.(ListIntents200JSONResponse)
	if !ok || len(list.Items) != 5 {
		t.Fatalf("list: %T %+v", resp, resp)
	}
	if n := db.reads.Load(); n != 1 {
		t.Errorf("listing 5 intents of one version read its definition %d times, want 1", n)
	}
	if _, err := s.GetIntent(ctx, GetIntentRequestObject{Id: list.Items[0].Id}); err != nil {
		t.Fatal(err)
	}
	if n := db.reads.Load(); n != 1 {
		t.Errorf("a GET after the list read the definition again (%d reads)", n)
	}
}
