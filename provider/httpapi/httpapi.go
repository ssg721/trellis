// Package httpapi carries the provider contract over HTTP, so a provider can
// run as its own program beside the reconciler (a sidecar):
//
//	POST /v1/apply, /v1/read, /v1/delete, /v1/lookup   a provider.Request in, a provider.Result out
//	GET  /healthz                          200 once it serves
//
// Handler serves any provider; Client is a provider that calls one. Neither
// adds behaviour, so a provider works the same either way.
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ssg721/trellis/provider"
)

// maxBody bounds a request or an answer, so neither side can be made to run
// out of memory.
const maxBody = 4 << 20

// codeNotFound is how provider.ErrNotFound travels.
const codeNotFound = "NOT_FOUND"

type failure struct {
	Error      provider.Error `json:"error"`
	ExternalID string         `json:"external_id,omitempty"`
}

// Handler serves p.
func Handler(p provider.Provider) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("POST /v1/apply", serve(p.Apply))
	mux.HandleFunc("POST /v1/read", serve(p.Read))
	mux.HandleFunc("POST /v1/delete", serve(p.Delete))
	mux.HandleFunc("POST /v1/lookup", serve(p.Lookup))
	return mux
}

type call func(context.Context, provider.Request) (provider.Result, error)

func serve(do call) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req provider.Request
		if err := decode(http.MaxBytesReader(w, r.Body, maxBody), &req); err != nil {
			answer(w, http.StatusBadRequest, failure{Error: provider.Error{Class: provider.Invalid, Code: "BAD_REQUEST", Message: err.Error()}})
			return
		}
		res, err := do(r.Context(), req)
		switch {
		case errors.Is(err, provider.ErrNotFound):
			answer(w, http.StatusNotFound, failure{Error: provider.Error{Class: provider.Invalid, Code: codeNotFound, Message: err.Error()}})
		case err != nil:
			answer(w, http.StatusUnprocessableEntity, failure{*provider.Classify(err), res.ExternalID})
		default:
			answer(w, http.StatusOK, res)
		}
	}
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // a client that left needs no answer
}

// Client is a provider running as its own program.
type Client struct {
	url  string
	http *http.Client
}

var _ provider.Provider = (*Client)(nil)

// NewClient returns the provider serving at url, such as http://127.0.0.1:9100.
func NewClient(url string) *Client {
	// Calls answer quickly (provider.Provider): a minute means it hangs.
	return &Client{url: strings.TrimRight(url, "/"), http: &http.Client{Timeout: time.Minute}}
}

func (c *Client) Apply(ctx context.Context, req provider.Request) (provider.Result, error) {
	return c.call(ctx, "/v1/apply", req)
}

func (c *Client) Read(ctx context.Context, req provider.Request) (provider.Result, error) {
	return c.call(ctx, "/v1/read", req)
}

func (c *Client) Delete(ctx context.Context, req provider.Request) (provider.Result, error) {
	return c.call(ctx, "/v1/delete", req)
}

func (c *Client) Lookup(ctx context.Context, req provider.Request) (provider.Result, error) {
	return c.call(ctx, "/v1/lookup", req)
}

func (c *Client) call(ctx context.Context, path string, req provider.Request) (provider.Result, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return provider.Result{}, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+path, bytes.NewReader(body))
	if err != nil {
		return provider.Result{}, err
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(r)
	if err != nil {
		return provider.Result{}, unreachable(err)
	}
	defer resp.Body.Close()

	in := io.LimitReader(resp.Body, maxBody)
	if resp.StatusCode == http.StatusOK {
		var res provider.Result
		if err := decode(in, &res); err != nil {
			return provider.Result{}, unreachable(err)
		}
		return res, nil
	}
	var f failure
	err = decode(in, &f)
	switch {
	case err == nil && resp.StatusCode == http.StatusNotFound && f.Error.Code == codeNotFound:
		return provider.Result{}, provider.ErrNotFound
	case err == nil && resp.StatusCode != http.StatusNotFound && f.Error.Class.Valid():
		return provider.Result{ExternalID: f.ExternalID}, &f.Error
	default: // not a provider's answer: never take a wrong address for "gone"
		return provider.Result{}, unreachable(fmt.Errorf("HTTP %d without a classified error", resp.StatusCode))
	}
}

// unreachable is a call whose outcome is unknown: transient, because
// repeating it is safe. Users see the code and message; the cause, which
// names addresses, is only for the log.
func unreachable(cause error) error {
	return fmt.Errorf("%w [%w]", &provider.Error{Class: provider.Transient, Code: "PROVIDER_UNREACHABLE",
		Message: "the cloud provider didn't answer; trying again", Unsettled: true}, cause)
}

// decode keeps numbers as json.Number, so none loses a digit on the way.
func decode(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	return dec.Decode(v)
}
