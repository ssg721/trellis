package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ssg721/trellis/internal/api"
	"github.com/ssg721/trellis/internal/compiler"
	"github.com/ssg721/trellis/internal/compiler/intenttype/builtin"
	"github.com/ssg721/trellis/internal/compiler/resolver"
)

func TestHandler(t *testing.T) {
	tests := []struct {
		method, path string
		wantStatus   int
		wantBody     string
	}{
		{http.MethodGet, "/healthz", http.StatusOK, "ok"},
		{http.MethodPost, "/healthz", http.StatusMethodNotAllowed, ""},
		{http.MethodGet, "/nope", http.StatusNotFound, ""},
		{http.MethodGet, "/", http.StatusFound, ""},
		{http.MethodGet, "/ui/", http.StatusOK, ""},
		{http.MethodGet, "/ui/app.js", http.StatusOK, ""},
		{http.MethodGet, "/ui/app.css", http.StatusOK, ""},
		{http.MethodGet, "/ui/missing.js", http.StatusNotFound, ""},
		{http.MethodPost, "/ui/", http.StatusMethodNotAllowed, ""},
	}
	h, err := newHandler(api.NewServer(nil, compiler.New(nil, resolver.Registry{"": resolver.DefaultStatic}, builtin.Compilers(), slog.New(slog.DiscardHandler)), slog.New(slog.DiscardHandler)), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, nil))
			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if tt.wantBody != "" && rec.Body.String() != tt.wantBody {
				t.Errorf("body = %q, want %q", rec.Body.String(), tt.wantBody)
			}
		})
	}
}

func TestRunStopsWhenContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, "127.0.0.1:0", http.NotFoundHandler(), slog.New(slog.DiscardHandler)) }()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run returned %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return after its context was cancelled")
	}
}
