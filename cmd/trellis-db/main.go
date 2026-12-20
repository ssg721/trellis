// Command trellis-db prepares a database for Trellis without Postgres's own
// tools (psql, createdb): it needs only a running Postgres.
//
//	trellis-db setup    create the database if it's missing, apply the schema if it isn't there
//	trellis-db reset    drop the trellis schema (every intent and resource), then setup
//
// The database is TRELLIS_DB_URL. setup never deletes anything.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	sqlschema "github.com/ssg721/trellis/sql"
)

const usage = `usage:
  trellis-db setup    create the database if it's missing, apply the schema if it isn't there
  trellis-db reset    drop every intent and resource, then setup
The database is TRELLIS_DB_URL.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Getenv("TRELLIS_DB_URL"), os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, url string, stdout, stderr io.Writer) int {
	if len(args) != 1 || (args[0] != "setup" && args[0] != "reset") {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if url == "" {
		fmt.Fprintln(stderr, "TRELLIS_DB_URL is not set")
		return 2
	}
	var err error
	if args[0] == "reset" {
		err = reset(ctx, url, stdout)
	}
	if err == nil {
		err = setup(ctx, url, stdout)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

// setup creates the database if it's missing and applies the schema if it
// isn't there. A database that has it gets the latest functions, and keeps
// its data.
func setup(ctx context.Context, url string, out io.Writer) error {
	conn, err := pgx.Connect(ctx, url)
	if code(err) == "3D000" { // invalid_catalog_name: no such database
		if err := createDatabase(ctx, url, out); err != nil {
			return err
		}
		conn, err = pgx.Connect(ctx, url)
	}
	if err != nil {
		return explain(url, err)
	}
	defer conn.Close(ctx)

	var present bool
	if err := conn.QueryRow(ctx, "select to_regclass('trellis.intents') is not null").Scan(&present); err != nil {
		return err
	}
	if present {
		// Reject unsupported legacy layouts before applying additive upgrades.
		var current bool
		err := conn.QueryRow(ctx, `select exists (select 1 from information_schema.columns
			where table_schema = 'trellis' and table_name = 'node_status' and column_name = 'open_call')`).Scan(&current)
		if err == nil && !current {
			err = errors.New("this database was made by an older version of Trellis; start again with make db-reset (it deletes every intent)")
		}
		if err != nil {
			return err
		}
		if _, err := conn.Exec(ctx, sqlschema.IdempotencyUpgrade); err != nil {
			return fmt.Errorf("upgrade intent uniqueness: %w", err)
		}
		if _, err := conn.Exec(ctx, sqlschema.Functions); err != nil {
			return fmt.Errorf("upgrade the graph commit: %w", err)
		}
		return nil
	}
	fmt.Fprintln(out, "Applying the schema")
	if _, err := conn.Exec(ctx, sqlschema.Schema); err != nil {
		return fmt.Errorf("apply the schema: %w", err)
	}
	return nil
}

// createDatabase creates the database url names, connected to the server's
// postgres database as the same user.
func createDatabase(ctx context.Context, url string, out io.Writer) error {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return err
	}
	name := cfg.Database
	cfg.Database = "postgres"
	admin, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return explain(url, err)
	}
	defer admin.Close(ctx)
	fmt.Fprintf(out, "Creating database %s\n", name)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		if code(err) == "42501" { // insufficient_privilege
			return fmt.Errorf("user %s may not create databases: create %q yourself, or use a user that can (DB_URL=postgres://USER:PASSWORD@HOST:PORT/%s)", cfg.User, name, name)
		}
		return fmt.Errorf("create database %s: %w", name, err)
	}
	return nil
}

// reset drops the trellis schema: every intent, resource and template. The
// fake cloud goes with it: its resources would belong to nothing.
func reset(ctx context.Context, url string, out io.Writer) error {
	conn, err := pgx.Connect(ctx, url)
	if code(err) == "3D000" {
		return nil // nothing to reset; setup creates it
	}
	if err != nil {
		return explain(url, err)
	}
	defer conn.Close(ctx)
	fmt.Fprintf(out, "Dropping every intent and resource in %s\n", where(url))
	_, err = conn.Exec(ctx, "set client_min_messages = warning; drop schema if exists trellis cascade; drop schema if exists fake_cloud cascade")
	return err
}

func code(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// where names a database without its password.
func where(url string) string {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return "TRELLIS_DB_URL"
	}
	return fmt.Sprintf("%s@%s:%d/%s", cfg.User, cfg.Host, cfg.Port, cfg.Database)
}

// explain turns a failed connection into what to do about it.
func explain(url string, err error) error {
	db := where(url)
	switch code(err) {
	case "28P01", "28000": // wrong password, or no such role
		return fmt.Errorf("Postgres refused %s: %v\n"+
			"Use a user that exists there, for example:\n"+
			"  make run DB_URL=postgres://postgres:PASSWORD@localhost:5432/trellis", db, short(err))
	}
	msg := err.Error()
	if strings.Contains(msg, "connection refused") || strings.Contains(msg, "no such file or directory") ||
		strings.Contains(msg, "dial error") || strings.Contains(msg, "timeout") {
		return fmt.Errorf("Can't reach Postgres at %s (%v).\n"+
			"Start Postgres, then run this again. Any of:\n"+
			"  brew services start postgresql@16\n"+
			"  open Postgres.app\n"+
			"  docker run -d --name trellis-pg -p 5432:5432 -e POSTGRES_USER=$USER -e POSTGRES_HOST_AUTH_METHOD=trust postgres:16\n"+
			"Or point to yours: make run DB_URL=postgres://USER:PASSWORD@HOST:PORT/trellis", db, short(err))
	}
	return fmt.Errorf("connect to %s: %w", db, err)
}

// short is the last part of a connection error: the reason, not the chain.
func short(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 {
		return msg[i+2:]
	}
	return msg
}
