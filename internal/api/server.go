package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/internal/store"
)

// Compiler is what the API needs from the compiler. *compiler.Compiler
// implements it.
type Compiler interface {
	// Commit plans a stored intent and commits it to the graph through db.
	// It returns a *core.CompileError the plan hits, or
	// core.ErrGraphChanged when the graph moved and the plan must be made
	// again; it holds nothing on the intent.
	Commit(ctx context.Context, db store.DBTX, id uuid.UUID) error
	// CommitLocked is Commit with the graph locked from the start, so it
	// can't hit core.ErrGraphChanged. Slower for everybody else.
	CommitLocked(ctx context.Context, db store.DBTX, id uuid.UUID) error
	// Hold records a compile error on the intent through db, as
	// trellis-compiler does.
	Hold(ctx context.Context, db store.DBTX, id uuid.UUID, ce *core.CompileError) error
}

// DB is a pool or a transaction: queries, and transactions (or savepoints)
// for a write and its graph commit.
type DB interface {
	store.DBTX
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Server implements the generated StrictServerInterface. Handlers stay thin:
// rules live in internal/core, SQL in internal/store.
type Server struct {
	db       DB
	q        *store.Queries
	log      *slog.Logger
	compiler Compiler // commits a write to the graph in its request

	// contracts caches compiled contracts by name@version. Published versions
	// never change, so an entry never goes stale.
	contracts sync.Map
}

var _ StrictServerInterface = (*Server)(nil)

// NewServer builds a server on db, a pool or a transaction. c must place
// roles with the resolvers trellis-compiler uses, so both see the same targets.
func NewServer(db DB, c Compiler, log *slog.Logger) *Server {
	return &Server{db: db, q: store.New(db), log: log, compiler: c}
}

// commitFunc commits a stored intent to the graph: Commit or CommitLocked.
type commitFunc func(ctx context.Context, db store.DBTX, id uuid.UUID) error

// writeAndCommit runs write and commits the intent it returns to the graph,
// in one transaction, and returns the intent as committed.
//   - With refuse set, a plan that conflicts with another intent
//     (SHARED_RESOURCE_CONFLICT, RESOURCE_IN_USE) rolls everything back, and
//     conflict is the 409 body to send.
//   - Any other compile error is held on the intent, which is still stored,
//     so the answer shows it.
//   - An error from write itself comes back as is, with nothing stored.
func (s *Server) writeAndCommit(ctx context.Context, refuse bool, write func(q *store.Queries) (store.TrellisIntent, error)) (row store.TrellisIntent, conflict *Error, err error) {
	row, conflict, err = s.tryWriteAndCommit(ctx, refuse, write, s.compiler.Commit)
	// The first plan is made without a lock, so others may join, leave or take
	// over a shared node meanwhile. Then plan again behind the lock, where
	// nothing can move: a request never loses twice. "In use" gets a second
	// look too, as the last one to use the node may just have left.
	inUse := conflict != nil && conflict.Error.Code == ErrorCodeRESOURCEINUSE
	if inUse || errors.Is(err, core.ErrGraphChanged) {
		s.log.Info("planning again with the graph locked", "err", err)
		row, conflict, err = s.tryWriteAndCommit(ctx, refuse, write, s.compiler.CommitLocked)
	}
	return row, conflict, err
}

func (s *Server) tryWriteAndCommit(ctx context.Context, refuse bool, write func(q *store.Queries) (store.TrellisIntent, error), commit commitFunc) (store.TrellisIntent, *Error, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return store.TrellisIntent{}, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }() // a no-op once committed
	q := s.q.WithTx(tx)
	row, err := write(q)
	if err != nil {
		return row, nil, err
	}

	// The commit runs in a savepoint: a failed apply_change aborts only the
	// savepoint, so a compile error can still be held in the transaction.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return row, nil, err
	}
	err = commit(ctx, sp, row.ID)
	if err != nil {
		if rbErr := sp.Rollback(ctx); rbErr != nil {
			return row, nil, rbErr
		}
	} else if err = sp.Commit(ctx); err != nil {
		return row, nil, err
	}
	var ce *core.CompileError
	if errors.As(err, &ce) {
		if refuse && (ce.Code == "SHARED_RESOURCE_CONFLICT" || ce.Code == "RESOURCE_IN_USE") {
			e := newError(ErrorCode(ce.Code), ce.Message, details(ce.Details))
			return row, &e, nil
		}
		err = s.compiler.Hold(ctx, tx, row.ID, ce)
	}
	if err != nil {
		return row, nil, err
	}
	if row, err = q.GetIntent(ctx, row.ID); err != nil {
		return row, nil, err
	}
	return row, nil, tx.Commit(ctx)
}

// Register adds the spec's routes to mux.
func Register(mux *http.ServeMux, s *Server, log *slog.Logger) (http.Handler, error) {
	ev, err := newEnvelopeValidator()
	if err != nil {
		return nil, err
	}
	strict := NewStrictHandlerWithOptions(s, nil, StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  paramErrorHandler(log),
		ResponseErrorHandlerFunc: responseErrorHandler(log),
	})
	return HandlerWithOptions(strict, StdHTTPServerOptions{
		BaseRouter:       mux,
		Middlewares:      []MiddlewareFunc{ev.middleware},
		ErrorHandlerFunc: paramErrorHandler(log),
	}), nil
}

func contractKey(name string, version int32) string { return name + "@" + strconv.Itoa(int(version)) }

// contract compiles a definition row's contract, once per name@version.
func (s *Server) contract(def store.TrellisIntentDefinition) (*core.Contract, error) {
	key := contractKey(def.Name, def.Version)
	if c, ok := s.contracts.Load(key); ok {
		return c.(*core.Contract), nil
	}
	c, err := core.NewContract(def.Contract)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	s.contracts.Store(key, c)
	return c, nil
}

// contractFor returns the contract of name@version, reading the definition
// only on a cache miss. Postgres refuses any change to a published version
// (intent_definitions_guard), so a cached entry never goes stale.
func (s *Server) contractFor(ctx context.Context, name string, version int32) (*core.Contract, error) {
	if c, ok := s.contracts.Load(contractKey(name, version)); ok {
		return c.(*core.Contract), nil
	}
	def, err := s.q.GetDefinitionVersion(ctx, store.GetDefinitionVersionParams{Name: name, Version: version})
	if err != nil {
		return nil, fmt.Errorf("definition %s@%d: %w", name, version, err)
	}
	return s.contract(def)
}

// CreateIntent stores a new intent (202), returns the live one an exact
// repeat matches (200), or refuses a different body under a taken name (409).
func (s *Server) CreateIntent(ctx context.Context, req CreateIntentRequestObject) (CreateIntentResponseObject, error) {
	b := req.Body
	bad := func(code ErrorCode, msg string, d ...ErrorDetail) (CreateIntentResponseObject, error) {
		return CreateIntent400JSONResponse{BadRequestJSONResponse(newError(code, msg, d))}, nil
	}

	// 1. The version: the one asked for, or the latest active one.
	def, err := s.definition(ctx, b.Definition, b.Version)
	var nf notFound
	if errors.As(err, &nf) {
		return bad(nf.code, nf.msg, ErrorDetail{Field: nf.field, Message: nf.detail})
	}
	if err != nil {
		return nil, err
	}
	c, err := s.contract(def)
	if err != nil {
		return nil, err
	}

	// 2. Vars against the contract.
	varsAny, err := core.DecodeJSON(b.Vars)
	if err != nil {
		return bad(ErrorCodeINVALIDREQUEST, "vars is not valid JSON")
	}
	if errs := c.Validate(varsAny); len(errs) > 0 {
		return bad(ErrorCodeINVALIDREQUEST, fmt.Sprintf("vars do not satisfy %s@%d", def.Name, def.Version), details(errs)...)
	}
	vars, _ := varsAny.(map[string]any)

	// 3. The exact form to store: defaults filled, numbers normalised.
	request, err := core.Prepare(core.Envelope{
		Definition: def.Name, Version: def.Version, Team: b.Team, Name: b.Name, Vars: vars,
	}, c)
	if err != nil {
		return bad(ErrorCodeINVALIDREQUEST, err.Error())
	}

	// 4. An exact repeat of a live intent is 200, even if its version has
	//    since been deprecated: checked before the status.
	if existing, err := s.q.GetLiveIntentByRequest(ctx, request); err == nil {
		return s.created(existing, c, false)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if def.Status != string(IntentDefinitionVersionStatusActive) {
		return bad(ErrorCodeDEFINITIONDEPRECATED,
			fmt.Sprintf("%s@%d is %s; new intents must use an active version", def.Name, def.Version, def.Status),
			ErrorDetail{Field: "version", Message: "status is " + def.Status})
	}

	key, err := c.IdempotencyKey(request)
	if err != nil {
		return nil, err
	}

	// 5. Insert and commit to the graph, in one transaction. A
	//    shared resource that exists with another configuration rolls it
	//    back: 409. The unique indexes decide races: no lock, and 25
	//    identical requests at once still make one intent.
	dims, err := dimensionsOf(request, c)
	if err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 3; attempt++ {
		row, conflict, err := s.writeAndCommit(ctx, true, func(q *store.Queries) (store.TrellisIntent, error) {
			return q.InsertIntent(ctx, store.InsertIntentParams{Request: request, Dimensions: dims, IdempotencyKey: key})
		})
		if conflict != nil {
			return CreateIntent409JSONResponse{ConflictJSONResponse(*conflict)}, nil
		}
		if err == nil {
			return s.created(row, c, true)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		// Someone holds the hash or the name. Which one?
		if existing, err := s.q.GetLiveIntentByRequest(ctx, request); err == nil {
			return s.created(existing, c, false)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if key != nil {
			if _, err := s.q.GetLiveIntentByIdempotencyKey(ctx, store.GetLiveIntentByIdempotencyKeyParams{Definition: def.Name, IdempotencyKey: key}); err == nil {
				return CreateIntent409JSONResponse{ConflictJSONResponse(newError(ErrorCodeIDEMPOTENCYCONFLICT,
					"another live intent already exists for these uniqueness inputs; use the existing intent or delete it before creating another", nil))}, nil
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return nil, err
			}
		}
		taken, err := s.q.GetLiveIntentByTeamName(ctx, store.GetLiveIntentByTeamNameParams{Team: b.Team, Name: b.Name})
		if err == nil {
			return CreateIntent409JSONResponse{ConflictJSONResponse(newError(ErrorCodeNAMECONFLICT,
				fmt.Sprintf("team %s already has a live intent named %s with a different body", b.Team, b.Name),
				differences(taken.Request, request)))}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		// The holder was deleted between our insert and our look-up: try again.
	}
	return nil, errors.New("create intent: the conflicting intent kept changing")
}

func (s *Server) created(row store.TrellisIntent, c *core.Contract, isNew bool) (CreateIntentResponseObject, error) {
	body, err := toIntent(row, c)
	if err != nil {
		return nil, err
	}
	etag := etag(row.Generation)
	if !isNew {
		return CreateIntent200JSONResponse{Body: body, Headers: CreateIntent200ResponseHeaders{ETag: &etag}}, nil
	}
	loc := "/v1/intents/" + row.ID.String()
	return CreateIntent202JSONResponse{Body: body, Headers: CreateIntent202ResponseHeaders{ETag: &etag, Location: &loc}}, nil
}

// GetIntent returns one intent, secrets masked.
func (s *Server) GetIntent(ctx context.Context, req GetIntentRequestObject) (GetIntentResponseObject, error) {
	row, err := s.liveIntent(ctx, req.Id)
	if errors.Is(err, pgx.ErrNoRows) {
		return GetIntent404JSONResponse{NotFoundJSONResponse(notFoundError(req.Id))}, nil
	}
	if err != nil {
		return nil, err
	}
	c, err := s.contractFor(ctx, row.Definition, row.Version)
	if err != nil {
		return nil, err
	}
	body, err := toIntent(row, c)
	if err != nil {
		return nil, err
	}
	e := etag(row.Generation)
	return GetIntent200JSONResponse{Body: body, Headers: GetIntent200ResponseHeaders{ETag: &e}}, nil
}

// RetryIntent retries the intent's blocked nodes now.
func (s *Server) RetryIntent(ctx context.Context, req RetryIntentRequestObject) (RetryIntentResponseObject, error) {
	row, err := s.liveIntent(ctx, req.Id)
	if errors.Is(err, pgx.ErrNoRows) {
		return RetryIntent404JSONResponse{NotFoundJSONResponse(notFoundError(req.Id))}, nil
	}
	if err != nil {
		return nil, err
	}
	n, err := s.q.RetryBlocked(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	d, err := s.q.RetryDeleting(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	h, err := s.q.RetryCompile(ctx, req.Id)
	if err != nil {
		return nil, err
	}
	n += d + h
	s.log.Info("retry requested", "intent", req.Id, "blocked_nodes", n)
	if h > 0 { // a held compile: try it now
		if row, err = s.retryCompile(ctx, row); err != nil {
			return nil, err
		}
	}
	c, err := s.contractFor(ctx, row.Definition, row.Version)
	if err != nil {
		return nil, err
	}
	body, err := toIntent(row, c)
	if err != nil {
		return nil, err
	}
	e := etag(row.Generation)
	return RetryIntent202JSONResponse{Body: body, Headers: RetryIntent202ResponseHeaders{ETag: &e}}, nil
}

var pathNameRE = regexp.MustCompile(`^[a-z]([a-z0-9-]*[a-z0-9])?$`)

// GetIntentDefinitionVersion returns one version's contract.
func (s *Server) GetIntentDefinitionVersion(ctx context.Context, req GetIntentDefinitionVersionRequestObject) (GetIntentDefinitionVersionResponseObject, error) {
	malformed := func(field string) (GetIntentDefinitionVersionResponseObject, error) {
		return GetIntentDefinitionVersion400JSONResponse{MalformedPathJSONResponse(newError(ErrorCodeINVALIDREQUEST,
			field+" is malformed", []ErrorDetail{{Field: field, Message: paramMessages[field]}}))}, nil
	}
	if !pathNameRE.MatchString(req.Name) || len(req.Name) > 63 {
		return malformed("name")
	}
	if req.Version < 1 {
		return malformed("version")
	}
	def, err := s.q.GetDefinitionVersion(ctx, store.GetDefinitionVersionParams{Name: req.Name, Version: req.Version})
	if errors.Is(err, pgx.ErrNoRows) {
		return GetIntentDefinitionVersion404JSONResponse{NotFoundJSONResponse(newError(ErrorCodeNOTFOUND,
			fmt.Sprintf("no intent type %s with version %d", req.Name, req.Version), nil))}, nil
	}
	if err != nil {
		return nil, err
	}
	var contract struct{ Vars, Outputs json.RawMessage }
	if err := json.Unmarshal(def.Contract, &contract); err != nil {
		return nil, err
	}
	return GetIntentDefinitionVersion200JSONResponse{
		Name: def.Name, Version: def.Version, Status: IntentDefinitionVersionStatus(def.Status),
		Vars: contract.Vars, Outputs: contract.Outputs, ContentHash: def.ContentHash,
	}, nil
}

// ListIntentDefinitions returns the catalog: every published version.
func (s *Server) ListIntentDefinitions(ctx context.Context, _ ListIntentDefinitionsRequestObject) (ListIntentDefinitionsResponseObject, error) {
	rows, err := s.q.ListDefinitionVersions(ctx)
	if err != nil {
		return nil, err
	}
	out := ListIntentDefinitions200JSONResponse{Items: make([]IntentDefinitionSummary, 0, len(rows))}
	for _, r := range rows {
		out.Items = append(out.Items, IntentDefinitionSummary{
			Name: r.Name, Version: r.Version, Status: IntentDefinitionVersionStatus(r.Status),
		})
	}
	return out, nil
}

// notFound explains why a request's definition or version can't be used.
type notFound struct {
	code               ErrorCode
	msg, field, detail string
}

func (n notFound) Error() string { return n.msg }

func (s *Server) definition(ctx context.Context, name string, version *int32) (store.TrellisIntentDefinition, error) {
	var def store.TrellisIntentDefinition
	var err error
	if version != nil {
		def, err = s.q.GetDefinitionVersion(ctx, store.GetDefinitionVersionParams{Name: name, Version: *version})
	} else {
		def, err = s.q.GetLatestActiveVersion(ctx, name)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return def, err
	}
	exists, err := s.q.DefinitionExists(ctx, name)
	if err != nil {
		return def, err
	}
	switch {
	case !exists:
		return def, notFound{ErrorCodeINVALIDREQUEST, "no intent type named " + name, "definition", "unknown intent type"}
	case version != nil:
		return def, notFound{ErrorCodeINVALIDREQUEST, fmt.Sprintf("%s has no version %d", name, *version), "version", "unknown version"}
	default:
		return def, notFound{ErrorCodeDEFINITIONDEPRECATED, name + " has no active version", "version", "no active version"}
	}
}

// toIntent builds the response body. It never shows a secret.
func toIntent(row store.TrellisIntent, c *core.Contract) (Intent, error) {
	v, err := core.DecodeJSON(row.Vars)
	if err != nil {
		return Intent{}, err
	}
	vars, _ := v.(map[string]any)
	masked, err := core.EncodeJSON(c.Mask(vars))
	if err != nil {
		return Intent{}, err
	}
	errs := []IntentError{}
	if len(row.Errors) > 0 {
		if err := json.Unmarshal(row.Errors, &errs); err != nil {
			return Intent{}, fmt.Errorf("intents.errors: %w", err)
		}
	}
	var outputs *json.RawMessage
	if len(row.Outputs) > 0 && string(row.Outputs) != "null" {
		o := row.Outputs
		outputs = &o
	}
	status, message := intentProgress(row, errs)
	return Intent{
		Id: row.ID, Definition: row.Definition, Version: row.Version, Team: row.Team, Name: row.Name,
		Vars: masked, Status: status, Message: message,
		Revision: row.Generation,
		Outputs:  outputs, Errors: errs, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}, nil
}

// intentProgress translates internal reconciliation stages into customer-facing progress.
func intentProgress(row store.TrellisIntent, errs []IntentError) (IntentStatus, string) {
	status := IntentStatus(row.Status)
	if status == IntentStatusPending || (status == IntentStatusReady && (row.Generation != row.CompiledGeneration || row.Generation != row.RealizedGeneration)) {
		switch {
		case row.CompiledGeneration < row.Generation:
			status = IntentStatusPending
		case row.Generation > 1:
			status = IntentStatusUpdating
		default:
			status = IntentStatusProvisioning
		}
	}
	messages := map[IntentStatus]string{
		IntentStatusPending:      "Request accepted. Preparing your resources.",
		IntentStatusProvisioning: "Creating your resources.",
		IntentStatusUpdating:     "Applying your latest settings.",
		IntentStatusReady:        "Your resources are ready.",
		IntentStatusBlocked:      "Your request needs attention before it can continue.",
		IntentStatusFailed:       "Your request could not be completed. Update the settings to continue.",
		IntentStatusDeleting:     "Removing your resources.",
		IntentStatusDeleted:      "Your resources have been removed.",
	}
	message := messages[status]
	if len(errs) > 0 {
		switch status {
		case IntentStatusBlocked, IntentStatusFailed:
			message = errs[0].Message
		default:
			message += " A temporary problem occurred; Trellis will retry automatically."
		}
	}
	return status, message
}

func etag(generation int64) string { return `"` + strconv.FormatInt(generation, 10) + `"` }

// differences names the envelope fields and vars where two stored requests
// differ. Only names: a secret's value is never shown.
func differences(live, asked []byte) []ErrorDetail {
	var a, b map[string]json.RawMessage
	_ = json.Unmarshal(live, &a)
	_ = json.Unmarshal(asked, &b)
	var out []ErrorDetail
	for _, f := range []string{"definition", "version"} {
		if canon(a[f]) != canon(b[f]) {
			out = append(out, ErrorDetail{Field: f, Message: "differs from the live intent"})
		}
	}
	var av, bv map[string]json.RawMessage
	_ = json.Unmarshal(a["vars"], &av)
	_ = json.Unmarshal(b["vars"], &bv)
	keys := map[string]bool{}
	for k := range av {
		keys[k] = true
	}
	for k := range bv {
		keys[k] = true
	}
	var names []string
	for k := range keys {
		if canon(av[k]) != canon(bv[k]) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	for _, k := range names {
		out = append(out, ErrorDetail{Field: "vars." + k, Message: "differs from the live intent"})
	}
	return out
}

// canon writes a JSON value in one form, so Postgres's spacing doesn't count
// as a difference.
func canon(raw json.RawMessage) string {
	if raw == nil {
		return ""
	}
	v, err := core.DecodeJSON(raw)
	if err != nil {
		return string(raw)
	}
	out, err := core.EncodeJSON(v)
	if err != nil {
		return string(raw)
	}
	return string(out)
}

func storedDimensions(raw []byte) map[string]string {
	out := map[string]string{}
	_ = json.Unmarshal(raw, &out)
	return out
}

// retryCompile commits a held compile now, as trellis-compiler would: any
// compile error is held again, and if the graph keeps moving the compiler
// finishes it.
func (s *Server) retryCompile(ctx context.Context, row store.TrellisIntent) (store.TrellisIntent, error) {
	after, _, err := s.writeAndCommit(ctx, false, func(q *store.Queries) (store.TrellisIntent, error) {
		return q.GetIntentForUpdate(ctx, row.ID)
	})
	if errors.Is(err, core.ErrGraphChanged) {
		return row, nil
	}
	if err != nil {
		return row, err
	}
	return after, nil
}
