package compiler_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ssg721/trellis/internal/api"
	"github.com/ssg721/trellis/internal/catalog"
	"github.com/ssg721/trellis/internal/compiler"
	"github.com/ssg721/trellis/internal/compiler/intenttype/builtin"
	"github.com/ssg721/trellis/internal/compiler/resolver"
	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/internal/store"
	"github.com/ssg721/trellis/internal/testdb"
)

// recorder records the name of every query sent to Postgres, as sqlc
// writes it in the SQL ("-- name: GetIntent :one").
type recorder struct {
	store.DBTX
	names []string
}

var queryName = regexp.MustCompile(`-- name: (\w+)`)

func (r *recorder) note(sql string) {
	if m := queryName.FindStringSubmatch(sql); m != nil {
		r.names = append(r.names, m[1])
	} else {
		r.names = append(r.names, "(unnamed)")
	}
}

func (r *recorder) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	r.note(sql)
	return r.DBTX.Exec(ctx, sql, args...)
}

func (r *recorder) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.note(sql)
	return r.DBTX.Query(ctx, sql, args...)
}

func (r *recorder) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.note(sql)
	return r.DBTX.QueryRow(ctx, sql, args...)
}

// noCompiler stores intents without compiling them, so the test compiles
// each one itself and sees every query.
type noCompiler struct{}

func (noCompiler) Commit(context.Context, store.DBTX, uuid.UUID) error { return nil }

func (noCompiler) CommitLocked(context.Context, store.DBTX, uuid.UUID) error { return nil }

func (noCompiler) Hold(context.Context, store.DBTX, uuid.UUID, *core.CompileError) error { return nil }

// shares is an intent type with n shared buckets, keyed on vars.prefix.
func shares(n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, `schema: trellis/template@1
name: shares-%d
owners: [platform]
graph_type: aws
versions:
  1:
    status: active
    roles: { default: aws }
    vars:
      prefix: { type: string }
    resources:
`, n)
	for i := range n {
		fmt.Fprintf(&b, "      b%d: { type: AWS::S3::Bucket, share: { key: { name: \"${vars.prefix}-%d\" } }, properties: { BucketName: \"${vars.prefix}-%d\" } }\n", i, i, i)
	}
	b.WriteString("    outputs:\n      prefix: \"${vars.prefix}\"\n")
	return b.String()
}

// A compile asks Postgres for the same five things however many shared
// resources the intent has, and reads its template and graph only the
// first time. Sharing still finds each resource's own node.
func TestCompileRoundTrips(t *testing.T) {
	ctx := context.Background()
	_, pool := testdb.New(t)
	for _, n := range []int{1, 3} {
		_, pub, err := core.LoadTemplate("shares.yaml", []byte(shares(n)), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := catalog.Publish(ctx, pool, pub); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TRELLIS_PLACEMENT_MAP", "")
	resolvers, err := resolver.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	c := compiler.New(pool, resolvers, builtin.Compilers(), log)
	srv := api.NewServer(pool, noCompiler{}, log)

	create := func(definition, name, prefix string) uuid.UUID {
		t.Helper()
		resp, err := srv.CreateIntent(ctx, api.CreateIntentRequestObject{Body: &api.CreateIntentRequest{
			Definition: definition, Team: "payments", Name: name,
			Vars: json.RawMessage(fmt.Sprintf(`{"prefix": %q}`, prefix)),
		}})
		if err != nil {
			t.Fatal(err)
		}
		ok, is := resp.(api.CreateIntent202JSONResponse)
		if !is {
			t.Fatalf("create %s: %T %+v", name, resp, resp)
		}
		return ok.Body.Id
	}
	compile := func(id uuid.UUID) []string {
		t.Helper()
		db := &recorder{DBTX: pool}
		if err := c.Commit(ctx, db, id); err != nil {
			t.Fatalf("compile %s: %v", id, err)
		}
		return db.names
	}

	// The first compile of a version reads its template; the first one
	// that finds the graph remembers it.
	first := compile(create("shares-1", "first", "p1"))
	if s := strings.Join(first, " "); !strings.Contains(s, "GetDefinitionVersion") || !strings.Contains(s, "InsertGraph") {
		t.Errorf("first compile: %s", s)
	}
	compile(create("shares-1", "second", "p2"))
	compile(create("shares-3", "third", "p3"))

	// From then on: five reads and the commit, with one shared resource or three.
	want := "GetIntent TeamTargets LiveNodesForIntent LiveEdgesForIntent LiveNodesByIdentity ApplyChange"
	one := strings.Join(compile(create("shares-1", "one", "q1")), " ")
	three := strings.Join(compile(create("shares-3", "three", "q3")), " ")
	if one != want || three != want {
		t.Errorf("round trips per compile:\n  want   %s\n  1 share  %s\n  3 shares %s", want, one, three)
	}
	t.Logf("one shared resource:    %s", one)
	t.Logf("three shared resources: %s", three)

	// A second intent with the same prefix joins every one of the three
	// nodes as a consumer, each resource on its own node.
	joiner := create("shares-3", "joiner", "q3")
	compile(joiner)
	var owner uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM trellis.intents WHERE name = 'three'`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	var same, consumers int
	err = pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE o.node_id = j.node_id),
		       count(*) FILTER (WHERE j.role = 'consumer')
		FROM trellis.node_membership o
		JOIN trellis.node_membership j ON j.resource_name = o.resource_name
		WHERE o.intent_id = $1 AND j.intent_id = $2`, owner, joiner).Scan(&same, &consumers)
	if err != nil {
		t.Fatal(err)
	}
	if same != 3 || consumers != 3 {
		t.Errorf("the joiner must consume each of the 3 nodes on its own resource: same node %d, consumer %d", same, consumers)
	}
}
