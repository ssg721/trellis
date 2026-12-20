package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/internal/store"
)

// Replace, delete and list intents.

// liveIntent returns an intent that hasn't finished deleting.
func (s *Server) liveIntent(ctx context.Context, id uuid.UUID) (store.TrellisIntent, error) {
	row, err := s.q.GetIntent(ctx, id)
	if err == nil && row.DeletedAt != nil {
		return row, pgx.ErrNoRows
	}
	return row, err
}

func notFoundError(id uuid.UUID) Error {
	return newError(ErrorCodeNOTFOUND, "no intent "+id.String(), nil)
}

// precondition checks If-Match against the intent's generation.
// It returns the error to answer with, or nil when they match.
func precondition(ifMatch *string, generation int64) (missing bool, stale *Error) {
	if ifMatch == nil || strings.TrimSpace(*ifMatch) == "" {
		return true, nil
	}
	want := etag(generation)
	if strings.TrimSpace(*ifMatch) != want {
		e := newError(ErrorCodePRECONDITIONFAILED,
			fmt.Sprintf("If-Match %s doesn't match the intent's current ETag %s; read it again and retry", *ifMatch, want), nil)
		return false, &e
	}
	return false, nil
}

var preconditionRequired = newError(ErrorCodePRECONDITIONREQUIRED, "send the intent's current ETag as If-Match", nil)

// ReplaceIntent stores a new spec for an intent. Only resources
// whose desired state changes are touched: the compiler's plan is a diff.
func (s *Server) ReplaceIntent(ctx context.Context, req ReplaceIntentRequestObject) (ReplaceIntentResponseObject, error) {
	bad := func(code ErrorCode, msg string, d ...ErrorDetail) (ReplaceIntentResponseObject, error) {
		return ReplaceIntent400JSONResponse{BadRequestJSONResponse(newError(code, msg, d))}, nil
	}
	row, err := s.liveIntent(ctx, req.Id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReplaceIntent404JSONResponse{NotFoundJSONResponse(notFoundError(req.Id))}, nil
	}
	if err != nil {
		return nil, err
	}
	if row.DeleteRequestedAt != nil {
		return ReplaceIntent409JSONResponse{ConflictJSONResponse(newError(ErrorCodeINTENTDELETING,
			"the intent is being deleted; it can no longer change", nil))}, nil
	}
	missing, stale := precondition(req.Params.IfMatch, row.Generation)
	if missing {
		return ReplaceIntent428JSONResponse{PreconditionRequiredJSONResponse(preconditionRequired)}, nil
	}
	if stale != nil {
		return ReplaceIntent412JSONResponse{PreconditionFailedJSONResponse(*stale)}, nil
	}

	// The envelope fields that name the intent can't change.
	b := req.Body
	var immutable []ErrorDetail
	for _, f := range []struct{ field, was, now string }{
		{"definition", row.Definition, b.Definition}, {"team", row.Team, b.Team}, {"name", row.Name, b.Name},
	} {
		if f.was != f.now {
			immutable = append(immutable, ErrorDetail{Field: f.field, Message: fmt.Sprintf("can't change (is %q)", f.was)})
		}
	}
	if len(immutable) > 0 {
		return bad(ErrorCodeIMMUTABLEFIELD, "these fields can't change after creation", immutable...)
	}
	// No version keeps the current one; another one is a migration.
	if b.Version != nil && *b.Version != row.Version {
		return bad(ErrorCodeNOMIGRATIONPATH,
			fmt.Sprintf("moving %s from version %d to %d needs a migration, which isn't supported yet", row.Definition, row.Version, *b.Version),
			ErrorDetail{Field: "version", Message: "must stay " + strconv.Itoa(int(row.Version))})
	}

	c, err := s.contractFor(ctx, row.Definition, row.Version)
	if err != nil {
		return nil, err
	}
	varsAny, err := core.DecodeJSON(b.Vars)
	if err != nil {
		return bad(ErrorCodeINVALIDREQUEST, "vars is not valid JSON")
	}
	if errs := c.Validate(varsAny); len(errs) > 0 {
		return bad(ErrorCodeINVALIDREQUEST, fmt.Sprintf("vars do not satisfy %s@%d", row.Definition, row.Version), details(errs)...)
	}
	vars, _ := varsAny.(map[string]any)
	request, err := core.Prepare(core.Envelope{Definition: row.Definition, Version: row.Version, Team: row.Team, Name: row.Name, Vars: vars}, c)
	if err != nil {
		return bad(ErrorCodeINVALIDREQUEST, err.Error())
	}

	// Vars the intent type marks immutable, compared after defaults.
	var oldReq, newReq struct{ Vars map[string]json.RawMessage }
	_ = json.Unmarshal(row.Request, &oldReq)
	_ = json.Unmarshal(request, &newReq)
	for _, v := range c.ImmutableVars() {
		if canon(oldReq.Vars[v]) != canon(newReq.Vars[v]) {
			immutable = append(immutable, ErrorDetail{Field: "vars." + v, Message: "can't change after creation"})
		}
	}
	if len(immutable) > 0 {
		return bad(ErrorCodeIMMUTABLEFIELD, "these vars can't change after creation", immutable...)
	}

	// Nothing changes: no new generation, nothing to compile.
	if canon(row.Request) == canon(request) {
		body, err := toIntent(row, c)
		if err != nil {
			return nil, err
		}
		e := etag(row.Generation)
		return ReplaceIntent200JSONResponse{Body: body, Headers: ReplaceIntent200ResponseHeaders{ETag: &e}}, nil
	}

	dims, err := dimensionsOf(request, c)
	if err != nil {
		return nil, err
	}
	key, err := c.IdempotencyKey(request)
	if err != nil {
		return nil, err
	}
	// Store and commit in one transaction. A conflict with a
	// shared resource's owner, or re-keying a shared resource others use,
	// rolls it back: 409.
	updated, conflict, err := s.writeAndCommit(ctx, true, func(q *store.Queries) (store.TrellisIntent, error) {
		return q.ReplaceIntentSpec(ctx, store.ReplaceIntentSpecParams{
			ID: req.Id, ExpectedGeneration: row.Generation, Request: request, Dimensions: dims, IdempotencyKey: key,
		})
	})
	if conflict != nil {
		return ReplaceIntent409JSONResponse{ConflictJSONResponse(*conflict)}, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		// Someone else changed or deleted it between our read and our write.
		return ReplaceIntent412JSONResponse{PreconditionFailedJSONResponse(newError(ErrorCodePRECONDITIONFAILED,
			"the intent changed while this request was handled; read it again and retry", nil))}, nil
	}
	if err != nil {
		return nil, err
	}
	body, err := toIntent(updated, c)
	if err != nil {
		return nil, err
	}
	e := etag(updated.Generation)
	return ReplaceIntent202JSONResponse{Body: body, Headers: ReplaceIntent202ResponseHeaders{ETag: &e}}, nil
}

// DeleteIntent starts teardown. The compiler closes every node of the
// intent; the reconciler deletes them in reverse dependency order and then
// marks the intent deleted.
func (s *Server) DeleteIntent(ctx context.Context, req DeleteIntentRequestObject) (DeleteIntentResponseObject, error) {
	row, err := s.liveIntent(ctx, req.Id)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeleteIntent404JSONResponse{NotFoundJSONResponse(notFoundError(req.Id))}, nil
	}
	if err != nil {
		return nil, err
	}
	if row.DeleteRequestedAt == nil {
		missing, stale := precondition(req.Params.IfMatch, row.Generation)
		if missing {
			return DeleteIntent428JSONResponse{PreconditionRequiredJSONResponse(preconditionRequired)}, nil
		}
		if stale != nil {
			return DeleteIntent412JSONResponse{PreconditionFailedJSONResponse(*stale)}, nil
		}
		// Request and commit in one transaction. An owner can't
		// delete what consumers still use: that rolls it back, 409.
		gen := row.Generation
		var conflict *Error
		row, conflict, err = s.writeAndCommit(ctx, true, func(q *store.Queries) (store.TrellisIntent, error) {
			return q.RequestDelete(ctx, store.RequestDeleteParams{ID: req.Id, ExpectedGeneration: gen})
		})
		if conflict != nil {
			return DeleteIntent409JSONResponse{ConflictJSONResponse(*conflict)}, nil
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return DeleteIntent412JSONResponse{PreconditionFailedJSONResponse(newError(ErrorCodePRECONDITIONFAILED,
				"the intent changed while this request was handled; read it again and retry", nil))}, nil
		}
		if err != nil {
			return nil, err
		}
	}
	// Already deleting: a retried DELETE changes nothing.
	c, err := s.contractFor(ctx, row.Definition, row.Version)
	if err != nil {
		return nil, err
	}
	body, err := toIntent(row, c)
	if err != nil {
		return nil, err
	}
	e := etag(row.Generation)
	return DeleteIntent202JSONResponse{Body: body, Headers: DeleteIntent202ResponseHeaders{ETag: &e}}, nil
}

// ListIntents returns one page of live intents matching every filter.
func (s *Server) ListIntents(ctx context.Context, req ListIntentsRequestObject) (ListIntentsResponseObject, error) {
	p := req.Params
	limit := int32(100)
	if p.Limit != nil {
		limit = *p.Limit
	}
	if limit < 1 || limit > 500 {
		return ListIntents400JSONResponse{BadRequestJSONResponse(newError(ErrorCodeINVALIDREQUEST, "limit must be 1 to 500",
			[]ErrorDetail{{Field: "limit", Message: "must be 1 to 500"}}))}, nil
	}
	sort := IntentSortId
	if p.Sort != nil {
		sort = *p.Sort
	}
	if !sort.Valid() {
		return ListIntents400JSONResponse{BadRequestJSONResponse(newError(ErrorCodeINVALIDREQUEST, "sort is unknown",
			[]ErrorDetail{{Field: "sort", Message: "must be id or recent"}}))}, nil
	}
	args := store.ListIntentsParams{MaxRows: limit, Dimensions: json.RawMessage(`{}`)}
	if p.Definition != nil {
		args.Definition = p.Definition
	}
	if p.Team != nil {
		args.Team = p.Team
	}
	if p.Status != nil {
		for _, st := range *p.Status {
			args.Statuses = append(args.Statuses, string(st))
		}
	}
	if p.Dimensions != nil && len(*p.Dimensions) > 0 {
		b, err := json.Marshal(*p.Dimensions)
		if err != nil {
			return nil, err
		}
		args.Dimensions = b
	}
	var after *cursor
	if p.After != nil {
		c, err := parseCursor(sort, *p.After)
		if err != nil {
			return ListIntents400JSONResponse{BadRequestJSONResponse(newError(ErrorCodeINVALIDREQUEST, "after is malformed",
				[]ErrorDetail{{Field: "after", Message: "must be the next value of a previous page with the same sort"}}))}, nil
		}
		after = &c
	}
	rows, err := s.listIntents(ctx, sort, args, after)
	if err != nil {
		return nil, err
	}
	out := ListIntents200JSONResponse{Items: make([]Intent, 0, len(rows))}
	// One definition read per name@version this process hasn't seen, not
	// one per row.
	for _, row := range rows {
		c, err := s.contractFor(ctx, row.Definition, row.Version)
		if err != nil {
			return nil, err
		}
		body, err := toIntent(row, c)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, body)
	}
	if int32(len(rows)) == limit {
		next := cursorOf(rows[len(rows)-1]).text(sort)
		out.Next = &next
	}
	return out, nil
}

func (s *Server) listIntents(ctx context.Context, sort IntentSort, args store.ListIntentsParams, after *cursor) ([]store.TrellisIntent, error) {
	if sort == IntentSortRecent {
		recent := store.ListRecentIntentsParams{
			Definition: args.Definition, Team: args.Team, Statuses: args.Statuses, Dimensions: args.Dimensions, MaxRows: args.MaxRows,
		}
		if after != nil {
			recent.AfterID, recent.AfterUpdatedAt = &after.id, &after.updatedAt
		}
		return s.q.ListRecentIntents(ctx, recent)
	}
	if after != nil {
		args.After = &after.id
	}
	return s.q.ListIntents(ctx, args)
}

// cursor is the place of a page's last row: its id, and for sort=recent when
// it last changed. Written as "<id>" or "<microseconds>_<id>"; Postgres keeps
// microseconds, so nothing is lost.
type cursor struct {
	updatedAt time.Time
	id        uuid.UUID
}

func cursorOf(row store.TrellisIntent) cursor { return cursor{updatedAt: row.UpdatedAt, id: row.ID} }

func (c cursor) text(sort IntentSort) string {
	if sort == IntentSortRecent {
		return strconv.FormatInt(c.updatedAt.UnixMicro(), 10) + "_" + c.id.String()
	}
	return c.id.String()
}

func parseCursor(sort IntentSort, text string) (c cursor, err error) {
	if sort == IntentSortRecent {
		at, id, _ := strings.Cut(text, "_")
		micros, err := strconv.ParseInt(at, 10, 64)
		if err != nil {
			return c, err
		}
		c.updatedAt, text = time.UnixMicro(micros), id
	}
	c.id, err = uuid.Parse(text)
	return c, err
}

// dimensionsOf reads a stored request's dimension vars, defaults included.
func dimensionsOf(request []byte, c *core.Contract) ([]byte, error) {
	v, err := core.DecodeJSON(request)
	if err != nil {
		return nil, err
	}
	m, _ := v.(map[string]any)
	vars, _ := m["vars"].(map[string]any)
	return json.Marshal(c.Dimensions(vars))
}
