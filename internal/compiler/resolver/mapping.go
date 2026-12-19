package resolver

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ssg721/trellis/internal/core"
)

// MappingName is the resolver a mapping file implements.
const MappingName = "org/placement-resolver@1"

// Mapping is the first real resolver: a table kept in the repo,
// reviewable and needing nothing running. Each rule matches some placement
// vars (and optionally a role) for one provider, and gives the target. The
// most specific match wins. The file is read again when it changes, so a
// remap needs no restart; targets already frozen on intents never move.
type Mapping struct {
	path string

	mu      sync.Mutex
	modTime time.Time
	size    int64
	table   *mappingFile
}

type mappingFile struct {
	Resolver string        `yaml:"resolver"`
	Version  string        `yaml:"version"`
	Rules    []mappingRule `yaml:"rules"`
}

type mappingRule struct {
	Match    map[string]string `yaml:"match"` // placement vars, plus "role"
	Provider string            `yaml:"provider"`
	Target   map[string]any    `yaml:"target"`
}

// NewMapping reads a mapping file.
func NewMapping(path string) (*Mapping, error) {
	m := &Mapping{path: path}
	if _, err := m.load(); err != nil {
		return nil, err
	}
	return m, nil
}

// load returns the table, reading the file again if it changed.
func (m *Mapping) load() (*mappingFile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := os.Stat(m.path)
	if err != nil {
		if m.table != nil {
			return m.table, nil // keep serving the last good table
		}
		return nil, err
	}
	if m.table != nil && st.ModTime().Equal(m.modTime) && st.Size() == m.size {
		return m.table, nil
	}
	src, err := os.ReadFile(m.path)
	if err != nil {
		return nil, err
	}
	var f mappingFile
	dec := yaml.NewDecoder(strings.NewReader(string(src)))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: %w", m.path, err)
	}
	if f.Resolver != MappingName || f.Version == "" {
		return nil, fmt.Errorf("%s: must say resolver: %s and a version", m.path, MappingName)
	}
	for i, r := range f.Rules {
		if len(r.Match) == 0 || r.Provider == "" || len(r.Target) == 0 {
			return nil, fmt.Errorf("%s: rules[%d] needs match, provider and target", m.path, i)
		}
	}
	m.table, m.modTime, m.size = &f, st.ModTime(), st.Size()
	return m.table, nil
}

// Resolve finds the most specific rule matching the request.
func (m *Mapping) Resolve(_ context.Context, req Request) (Result, error) {
	t, err := m.load()
	if err != nil {
		return Result{}, &Error{Class: core.OutcomeTransient, Code: "RESOLVER_UNAVAILABLE", Message: err.Error()}
	}
	have := map[string]string{"role": req.Role}
	for k, v := range req.Placement {
		s, ok := v.(string)
		if !ok {
			return Result{}, &Error{Class: core.OutcomeInvalid, Code: "PLACEMENT_INVALID", Message: fmt.Sprintf("%s must be a string", k)}
		}
		have[k] = s
	}
	best, bestScore, tie := -1, -1, false
	for i, r := range t.Rules {
		if r.Provider != req.Provider || !matches(r.Match, have) {
			continue
		}
		switch score := len(r.Match); {
		case score > bestScore:
			best, bestScore, tie = i, score, false
		case score == bestScore:
			tie = true
		}
	}
	if best < 0 {
		return Result{}, &Error{Class: core.OutcomeActionRequired, Code: "PLACEMENT_NOT_MAPPED",
			Message: fmt.Sprintf("no %s target is mapped for %s (role %s)", req.Provider, describe(req.Placement), req.Role)}
	}
	if tie {
		return Result{}, &Error{Class: core.OutcomeInvalid, Code: "PLACEMENT_AMBIGUOUS",
			Message: fmt.Sprintf("several %s targets match %s (role %s) equally", req.Provider, describe(req.Placement), req.Role)}
	}
	target := make(map[string]any, len(t.Rules[best].Target))
	for k, v := range t.Rules[best].Target {
		target[k] = v
	}
	return Result{Target: target, Version: MappingName + "+" + t.Version}, nil
}

func matches(want, have map[string]string) bool {
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

func describe(p map[string]any) string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%v", k, p[k])
	}
	return strings.Join(parts, ", ")
}
