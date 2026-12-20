package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ssg721/trellis/internal/testdb"
)

// setup creates a missing database and applies the schema once; reset
// empties it; neither needs psql.
func TestSetupAndReset(t *testing.T) {
	admin := os.Getenv(testdb.EnvURL)
	if admin == "" {
		t.Skipf("%s is not set", testdb.EnvURL)
	}
	ctx := context.Background()
	cfg, err := pgx.ParseConfig(admin)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("trellis_db_test_%d", time.Now().UnixNano())
	url := strings.Replace(admin, "/"+cfg.Database+"?", "/"+name+"?", 1)
	if url == admin {
		t.Fatalf("can't build a database URL from %s", admin)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(ctx, admin)
		if err == nil {
			_, _ = c.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			c.Close(ctx)
		}
	})

	exec := func(args ...string) string {
		t.Helper()
		var out, errs bytes.Buffer
		if rc := run(ctx, args, url, &out, &errs); rc != 0 {
			t.Fatalf("trellis-db %v: exit %d: %s", args, rc, errs.String())
		}
		return out.String()
	}
	count := func() string {
		t.Helper()
		c, err := pgx.Connect(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close(ctx)
		var n int
		if err := c.QueryRow(ctx, "select count(*) from trellis.intent_definitions").Scan(&n); err != nil {
			return "no schema"
		}
		return fmt.Sprint(n)
	}

	if out := exec("setup"); !strings.Contains(out, "Creating database "+name) || !strings.Contains(out, "Applying the schema") {
		t.Errorf("first setup: %q", out)
	}
	if got := count(); got != "0" {
		t.Errorf("after setup: %s", got)
	}

	c, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Exec(ctx, `insert into trellis.intent_definitions (name, version, contract, template, content_hash)
		values ('x', 1, '{"vars":{},"outputs":{}}', '{}', repeat('a', 64))`)
	c.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if out := exec("setup"); out != "" {
		t.Errorf("a second setup must change nothing: %q", out)
	}
	if got := count(); got != "1" {
		t.Errorf("setup must keep data: %s rows", got)
	}
	if out := exec("reset"); !strings.Contains(out, "Dropping") || !strings.Contains(out, "Applying the schema") {
		t.Errorf("reset: %q", out)
	}
	if got := count(); got != "0" {
		t.Errorf("after reset: %s rows", got)
	}

	// A database from before handovers gets the new graph commit, and only it.
	c, err = pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, `drop function trellis.apply_change(jsonb, jsonb);
		create function trellis.apply_change(change jsonb) returns integer language sql as 'select 1'`); err != nil {
		t.Fatal(err)
	}
	exec("setup")
	var arguments string
	if err := c.QueryRow(ctx, `select coalesce(string_agg(pronargs::text, ' '), 'none') from pg_proc
		where proname = 'apply_change' and pronamespace = 'trellis'::regnamespace`).Scan(&arguments); err != nil || arguments != "2" {
		t.Errorf("after the upgrade, apply_change takes %s arguments, want only the one with 2: %v", arguments, err)
	}

	// A database from before a schema change says so, and how to go on.
	if _, err := c.Exec(ctx, "alter table trellis.node_status drop column open_call"); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	if rc := run(ctx, []string{"setup"}, url, &out, &errs); rc == 0 || !strings.Contains(errs.String(), "make db-reset") {
		t.Errorf("an outdated database: exit %d, %q", rc, errs.String())
	}
}

// No Postgres: say how to start one.
func TestExplainsMissingPostgres(t *testing.T) {
	var out, errs bytes.Buffer
	rc := run(context.Background(), []string{"setup"}, "postgres://me@127.0.0.1:1/trellis?connect_timeout=2", &out, &errs)
	if rc != 1 || !strings.Contains(errs.String(), "Can't reach Postgres at me@127.0.0.1:1/trellis") ||
		!strings.Contains(errs.String(), "brew services start") {
		t.Errorf("exit %d: %s", rc, errs.String())
	}
}
