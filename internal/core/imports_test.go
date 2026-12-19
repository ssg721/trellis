package core

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// TestRulesArePure enforces the dependency rule:
// the packages that hold the rules do no I/O on their own. core imports no
// other Trellis package; plan imports only core.
func TestRulesArePure(t *testing.T) {
	const trellis = "github.com/ssg721/trellis/"
	forbidden := []string{"database/sql", "net", "os", "github.com/jackc/pgx"}
	for dir, allowed := range map[string]string{".": "", "../compiler/plan": trellis + "internal/core"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no Go files in %s: %v", dir, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range f.Imports {
				path := strings.Trim(imp.Path.Value, `"`)
				if strings.HasPrefix(path, trellis) && path != allowed {
					t.Errorf("%s imports %s: the rules must not depend on the rest of Trellis", file, path)
				}
				for _, bad := range forbidden {
					if path == bad || strings.HasPrefix(path, bad+"/") {
						t.Errorf("%s imports %s: the rules must stay pure", file, path)
					}
				}
			}
		}
	}
}
