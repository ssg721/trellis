// Package catalog publishes template versions into intent_definitions.
package catalog

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/internal/store"
)

// Action says what Publish did with one version.
type Action string

const (
	Inserted      Action = "published"
	StatusChanged Action = "status changed"
	Unchanged     Action = "unchanged"
)

// Result is one version's outcome.
type Result struct {
	Version int32
	Action  Action
	Status  string
}

// ErrChanged means a published version's content differs from the file.
var ErrChanged = errors.New("a published version can't change; publish a new version instead")

// Publish stores every version of one template in one transaction. New
// versions are inserted; a published version must have the same content
// hash, and only its status may move forward. Nothing is written if any
// version is refused.
func Publish(ctx context.Context, pool *pgxpool.Pool, versions []core.Published) ([]Result, error) {
	if len(versions) == 0 {
		return nil, nil
	}
	name := versions[0].Name
	var results []Result
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		existing, err := q.LockDefinitionVersions(ctx, name)
		if err != nil {
			return err
		}
		inFile := map[int32]bool{}
		for _, v := range versions {
			inFile[v.Version] = true
		}
		stored := map[int32]store.LockDefinitionVersionsRow{}
		for _, row := range existing {
			stored[row.Version] = row
			if !inFile[row.Version] {
				return fmt.Errorf("%s@%d is published and can't be removed; mark it retired instead", name, row.Version)
			}
		}
		for _, v := range versions {
			row, ok := stored[v.Version]
			switch {
			case !ok:
				err = q.InsertDefinitionVersion(ctx, store.InsertDefinitionVersionParams{
					Name: v.Name, Version: v.Version, Status: v.Status,
					Contract: v.Contract, Template: v.Template, ContentHash: v.ContentHash,
				})
				results = append(results, Result{v.Version, Inserted, v.Status})
			case row.ContentHash != v.ContentHash:
				return fmt.Errorf("%s@%d: %w (stored hash %.12s…, file hash %.12s…)", name, v.Version, ErrChanged, row.ContentHash, v.ContentHash)
			case row.Status != v.Status:
				err = q.SetDefinitionStatus(ctx, store.SetDefinitionStatusParams{Name: name, Version: v.Version, Status: v.Status})
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) {
					return fmt.Errorf("%s@%d: %s", name, v.Version, pgErr.Message)
				}
				results = append(results, Result{v.Version, StatusChanged, v.Status})
			default:
				results = append(results, Result{v.Version, Unchanged, v.Status})
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}
