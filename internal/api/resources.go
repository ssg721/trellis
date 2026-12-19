package api

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/ssg721/trellis/internal/store"
)

// Operator views: resources and the graph. Unlike intents, these
// show targets and cloud ids.

// ListResources returns one page of live resources matching every filter.
func (s *Server) ListResources(ctx context.Context, req ListResourcesRequestObject) (ListResourcesResponseObject, error) {
	p := req.Params
	bad := func(field, msg string) (ListResourcesResponseObject, error) {
		return ListResources400JSONResponse{BadRequestJSONResponse(newError(ErrorCodeINVALIDREQUEST, field+" is malformed",
			[]ErrorDetail{{Field: field, Message: msg}}))}, nil
	}
	args := store.ListResourcesParams{MaxRows: 100, Dimensions: json.RawMessage(`{}`),
		Provider: p.Provider, Type: p.Type, Definition: p.Definition, Team: p.Team}
	if p.Limit != nil {
		if *p.Limit < 1 || *p.Limit > 500 {
			return bad("limit", "must be 1 to 500")
		}
		args.MaxRows = *p.Limit
	}
	if p.Phase != nil {
		ph := string(*p.Phase)
		args.Phase = &ph
	}
	if p.Dimensions != nil && len(*p.Dimensions) > 0 {
		b, err := json.Marshal(*p.Dimensions)
		if err != nil {
			return nil, err
		}
		args.Dimensions = b
	}
	if p.After != nil {
		after, err := uuid.Parse(*p.After)
		if err != nil {
			return bad("after", "must be the next value of a previous page")
		}
		args.After = &after
	}
	rows, err := s.q.ListResources(ctx, args)
	if err != nil {
		return nil, err
	}
	out := ListResources200JSONResponse{Items: make([]Resource, 0, len(rows))}
	for _, r := range rows {
		out.Items = append(out.Items, toResource(r))
	}
	if int32(len(rows)) == args.MaxRows {
		next := rows[len(rows)-1].NodeID.String()
		out.Next = &next
	}
	return out, nil
}

// GetResource returns one live resource.
func (s *Server) GetResource(ctx context.Context, req GetResourceRequestObject) (GetResourceResponseObject, error) {
	id := req.Id
	rows, err := s.q.ListResources(ctx, store.ListResourcesParams{NodeID: &id, MaxRows: 1, Dimensions: json.RawMessage(`{}`)})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return GetResource404JSONResponse{NotFoundJSONResponse(newError(ErrorCodeNOTFOUND, "no live resource "+id.String(), nil))}, nil
	}
	return GetResource200JSONResponse(toResource(rows[0])), nil
}

// GetGraph returns one graph's live nodes and edges.
func (s *Server) GetGraph(ctx context.Context, req GetGraphRequestObject) (GetGraphResponseObject, error) {
	g, err := s.q.GetGraph(ctx, req.Params.GraphType)
	if err != nil {
		if isNoRows(err) {
			return GetGraph404JSONResponse{NotFoundJSONResponse(newError(ErrorCodeNOTFOUND, "no graph "+req.Params.GraphType, nil))}, nil
		}
		return nil, err
	}
	nodes, err := s.q.GraphNodes(ctx, g.ID)
	if err != nil {
		return nil, err
	}
	edges, err := s.q.GraphEdges(ctx, g.ID)
	if err != nil {
		return nil, err
	}
	out := GetGraph200JSONResponse{GraphType: g.GraphType, Version: g.CurrentVersion,
		Nodes: make([]GraphNode, 0, len(nodes)), Edges: make([]GraphEdge, 0, len(edges))}
	for _, n := range nodes {
		out.Nodes = append(out.Nodes, GraphNode{Id: n.NodeID, Provider: n.Provider, Type: n.Type, Kind: n.Kind,
			Phase: Phase(n.Phase), Owner: n.Owner, Members: n.Members})
	}
	for _, e := range edges {
		out.Edges = append(out.Edges, GraphEdge{From: e.FromNodeID, To: e.ToNodeID})
	}
	return out, nil
}

func toResource(r store.ListResourcesRow) Resource {
	errs := []IntentError{}
	if r.ErrorClass != nil && r.Phase != "ready" {
		var last struct{ Code, Message string }
		_ = json.Unmarshal(r.LastError, &last)
		errs = append(errs, IntentError{Class: IntentErrorClass(*r.ErrorClass), Code: last.Code, Message: last.Message})
	}
	consumers := r.Consumers
	if consumers == nil {
		consumers = []uuid.UUID{}
	}
	return Resource{
		Id: r.NodeID, GraphType: r.GraphType, Provider: r.Provider, Type: r.Type, Kind: ResourceKind(r.Kind),
		Phase: Phase(r.Phase), Target: r.Target, Dimensions: r.Dimensions, Outputs: r.Outputs,
		ExternalId: r.ExternalID, SinceVersion: r.SinceVersion, Owner: r.Owner, Consumers: consumers, Errors: errs,
	}
}
