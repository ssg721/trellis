package api

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"

	apispec "github.com/ssg721/trellis/api"
	"github.com/ssg721/trellis/internal/core"
)

// maxBodyBytes caps a request body. Intents are small; this stops a client
// from making the API read an unbounded body.
const maxBodyBytes = 1 << 20

// specSchema compiles one schema from components/schemas of the embedded
// spec. OpenAPI 3.1 schemas are JSON Schema 2020-12, so the library that
// checks vars checks the envelope too.
func specSchema(name string) (*jsonschema.Schema, error) {
	var doc any
	if err := yaml.Unmarshal(apispec.OpenAPI, &doc); err != nil {
		return nil, fmt.Errorf("parse api/openapi.yaml: %w", err)
	}
	raw, err := core.EncodeJSON(doc)
	if err != nil {
		return nil, err
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	if err := c.AddResource("openapi.json", v); err != nil {
		return nil, err
	}
	return c.Compile("openapi.json#/components/schemas/" + name)
}

// envelopeValidator checks a create request's body against the spec before
// the generated code decodes it. Go's JSON decoder ignores unknown fields, so
// without this a request carrying `resources` would be accepted with that
// field silently dropped. It also rewrites every number in its shortest exact
// form, so `"version": 2.0` decodes as 2.
type envelopeValidator struct {
	schema *jsonschema.Schema
}

func newEnvelopeValidator() (*envelopeValidator, error) {
	s, err := specSchema("CreateIntentRequest")
	if err != nil {
		return nil, err
	}
	return &envelopeValidator{schema: s}, nil
}

// middleware runs for the requests that carry an envelope: POST /v1/intents
// and PUT /v1/intents/{id}.
func (ev *envelopeValidator) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Pattern != "POST /v1/intents" && r.Pattern != "PUT /v1/intents/{id}" {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				writeError(w, http.StatusBadRequest, ErrorCodeINVALIDREQUEST, fmt.Sprintf("the body is larger than %d bytes", maxBodyBytes), nil)
				return
			}
			writeError(w, http.StatusBadRequest, ErrorCodeINVALIDREQUEST, "can't read the body", nil)
			return
		}
		v, err := core.DecodeJSON(body)
		if err != nil {
			writeError(w, http.StatusBadRequest, ErrorCodeINVALIDREQUEST, "the body is not valid JSON: "+err.Error(), nil)
			return
		}
		if errs := core.ValidateSchema(ev.schema, v, ""); len(errs) > 0 {
			writeError(w, http.StatusBadRequest, ErrorCodeINVALIDREQUEST, "the request does not match the envelope", details(errs))
			return
		}
		norm, err := core.NormalizeValue(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, ErrorCodeINVALIDREQUEST, err.Error(), nil)
			return
		}
		clean, err := core.EncodeJSON(norm)
		if err != nil {
			writeError(w, http.StatusBadRequest, ErrorCodeINVALIDREQUEST, err.Error(), nil)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(clean))
		r.ContentLength = int64(len(clean))
		next.ServeHTTP(w, r)
	})
}

func details(errs []core.FieldError) []ErrorDetail {
	out := make([]ErrorDetail, len(errs))
	for i, e := range errs {
		out[i] = ErrorDetail{Field: e.Field, Message: e.Message}
	}
	return out
}
