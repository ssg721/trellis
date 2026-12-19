// Command trellis-template checks intent templates and publishes them into
// the catalog. It runs in CI and deploys, never for users.
//
//	trellis-template check FILE...   check templates; no database needed
//	trellis-template load FILE...    check, then publish into TRELLIS_DB_URL
//
// Fragments a template imports are read from the fragments/ folder next to
// it, such as templates/fragments/org-placement@1.yaml.
//
// A file with any problem is refused as a whole, and every problem is listed.
// A published version can't change: load refuses a different content hash,
// and the database refuses it too. Only a version's status may move forward.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ssg721/trellis/internal/catalog"
	"github.com/ssg721/trellis/internal/compiler/intenttype/builtin"
	"github.com/ssg721/trellis/internal/core"
)

const usage = `usage:
  trellis-template check FILE...   check templates
  trellis-template load FILE...    check, then publish into TRELLIS_DB_URL`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Getenv("TRELLIS_DB_URL"), os.Stdout, os.Stderr))
}

// run returns the exit code: 0 done, 1 a template or the database refused, 2 bad usage.
func run(ctx context.Context, args []string, dbURL string, stdout, stderr io.Writer) int {
	if len(args) < 2 || (args[0] != "check" && args[0] != "load") {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	cmd, files := args[0], args[1:]

	type loaded struct {
		file string
		pub  []core.Published
	}
	var all []loaded
	failed := false
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(stderr, err)
			failed = true
			continue
		}
		frags, err := loadFragments(filepath.Join(filepath.Dir(f), "fragments"))
		if err != nil {
			fmt.Fprintln(stderr, err)
			failed = true
			continue
		}
		_, pub, err := core.LoadTemplate(f, src, frags)
		if err == nil {
			err = compilersExist(f, pub)
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			failed = true
			continue
		}
		all = append(all, loaded{f, pub})
		for _, p := range pub {
			fmt.Fprintf(stdout, "%s: %s@%d %s ok (%.12s)\n", f, p.Name, p.Version, p.Status, p.ContentHash)
		}
	}
	if failed {
		return 1
	}
	if cmd == "check" {
		return 0
	}

	if dbURL == "" {
		fmt.Fprintln(stderr, "TRELLIS_DB_URL is not set")
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer pool.Close()
	for _, l := range all {
		results, err := catalog.Publish(ctx, pool, l.pub)
		if err != nil {
			fmt.Fprintf(stderr, "%s: refused: %v\n", l.file, err)
			if errors.Is(err, catalog.ErrChanged) {
				fmt.Fprintln(stderr, "  published versions never change; add a new version instead")
			}
			return 1
		}
		for _, r := range results {
			fmt.Fprintf(stdout, "%s: %s@%d %s (%s)\n", l.file, l.pub[0].Name, r.Version, r.Action, r.Status)
		}
	}
	return 0
}

// compilersExist refuses a version whose compiler this build doesn't carry:
// the programs that compile intents would have none either.
func compilersExist(file string, pub []core.Published) error {
	compilers := builtin.Compilers()
	for _, p := range pub {
		t, err := core.ParseCompiledTemplate(p.Template)
		if err != nil {
			return err
		}
		if _, err := compilers.Get(t.Compiler); err != nil {
			return fmt.Errorf("%s: versions.%d.compiler: no compiler %q in this build (registered: %s)",
				file, p.Version, t.Compiler, strings.Join(compilers.Names(), ", "))
		}
	}
	return nil
}

// loadFragments reads every fragment in dir, keyed by its name@version.
// A missing folder means no fragments.
func loadFragments(dir string) (core.Fragments, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	out := core.Fragments{}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		frag, problems := core.ParseFragment(src)
		if len(problems) > 0 {
			return nil, fmt.Errorf("%s: %s", f, strings.Join(problems, "; "))
		}
		if _, dup := out[frag.Key()]; dup {
			return nil, fmt.Errorf("%s: a second fragment %s", f, frag.Key())
		}
		out[frag.Key()] = src
	}
	return out, nil
}
