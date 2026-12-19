package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/httpapi"
)

// stub answers every call with res and err, and keeps the request it got.
type stub struct {
	got provider.Request
	res provider.Result
	err error
}

func (s *stub) Apply(_ context.Context, r provider.Request) (provider.Result, error) {
	s.got = r
	return s.res, s.err
}
func (s *stub) Read(c context.Context, r provider.Request) (provider.Result, error) {
	return s.Apply(c, r)
}
func (s *stub) Lookup(c context.Context, r provider.Request) (provider.Result, error) {
	return s.Apply(c, r)
}
func (s *stub) Delete(c context.Context, r provider.Request) (provider.Result, error) {
	return s.Apply(c, r)
}

// A request and a result arrive as they were sent, every digit kept.
func TestNothingIsLostOnTheWay(t *testing.T) {
	big := json.Number("12345678901234567890.5")
	req := provider.Request{NodeID: uuid.New(), DesiredVersion: 7, Operation: provider.OpUpdate, Token: "tok", Type: "T",
		ExternalID: "x", Target: map[string]any{"account": "1"}, Properties: map[string]any{"N": big, "L": []any{"<a&b>"}}, Tags: map[string]any{"k": "v"}}
	for _, res := range []provider.Result{{ExternalID: "x", Outputs: map[string]any{"N": big}}, {InProgress: true}} {
		s := &stub{res: res}
		srv := httptest.NewServer(httpapi.Handler(s))
		got, err := httpapi.NewClient(srv.URL+"/").Apply(context.Background(), req)
		srv.Close()
		if err != nil || !reflect.DeepEqual(got, res) || !reflect.DeepEqual(s.got, req) {
			t.Errorf("got %+v %v\nsent %+v\nprovider saw %+v", got, err, req, s.got)
		}
	}
}

func TestErrorsKeepTheirMeaning(t *testing.T) {
	ctx := context.Background()
	s := &stub{}
	srv := httptest.NewServer(httpapi.Handler(s))
	c := httpapi.NewClient(srv.URL)
	for _, want := range []*provider.Error{
		{Class: provider.ActionRequired, Code: "QUOTA", Message: "ask for more"},
		{Class: provider.Invalid, Code: "NOT_FOUND", Message: "a cloud's own code, not a missing resource"},
	} {
		s.err = want
		if _, err := c.Apply(ctx, provider.Request{}); errors.Is(err, provider.ErrNotFound) || *provider.Classify(err) != *want {
			t.Errorf("want %v, got %v", want, err)
		}
	}
	s.err = provider.ErrNotFound
	if _, err := c.Read(ctx, provider.Request{}); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("not found: %v", err)
	}
	s.err = errors.New("boom")
	if _, err := c.Delete(ctx, provider.Request{}); provider.Classify(err).Class != provider.Transient {
		t.Errorf("unclassified: %v", err)
	}

	// Gone, or not a provider at all: try again, and don't show users addresses.
	srv.Close()
	urls := []string{srv.URL}
	for status, body := range map[int]string{502: "bad gateway", 404: `{"message":"no such page"}`, 500: `{"error":{"class":"surprise","code":"X"}}`} {
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, body, status) }))
		defer other.Close()
		urls = append(urls, other.URL)
	}
	for _, url := range urls {
		_, err := httpapi.NewClient(url).Apply(ctx, provider.Request{})
		if pe := provider.Classify(err); pe.Class != provider.Transient || pe.Code != "PROVIDER_UNREACHABLE" || strings.Contains(pe.Message, "127.0.0.1") {
			t.Errorf("%s: %+v", url, pe)
		}
	}
}

func TestRefusesWhatItCannotRead(t *testing.T) {
	srv := httptest.NewServer(httpapi.Handler(&stub{}))
	defer srv.Close()
	for name, body := range map[string]string{"not JSON": "{", "too big": `{"type":"` + strings.Repeat("x", 5<<20) + `"}`} {
		resp, err := http.Post(srv.URL+"/v1/apply", "application/json", strings.NewReader(body))
		if err != nil || resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %v %v", name, resp, err)
		}
	}
}
