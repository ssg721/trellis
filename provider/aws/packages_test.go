package aws_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// One package per AWS service: each uses only its own AWS APIs, and none
// knows another. Only the provider itself puts them together (services.go).
func TestServicesStandApart(t *testing.T) {
	const (
		ours = "github.com/ssg721/trellis/provider/aws"
		sdk  = "github.com/aws/aws-sdk-go-v2/service/"
	)
	for dir, apis := range map[string][]string{
		".":               {"sts"},
		"cloudcontrol":    {"cloudcontrol", "cloudformation"},
		"ec2":             {"ec2"},
		"route53":         {"route53"},
		"internal/awserr": nil,
		"internal/lookup": nil,
		"internal/props":  nil,
	} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		if len(files) == 0 {
			t.Errorf("%s has no code", dir)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range f.Imports {
				p := strings.Trim(imp.Path.Value, `"`)
				if api, ok := strings.CutPrefix(p, sdk); ok && !slices.Contains(apis, strings.Split(api, "/")[0]) {
					t.Errorf("%s calls another service: %s", path, p)
				}
				if dir != "." && strings.HasPrefix(p, ours) && !strings.HasPrefix(p, ours+"/internal/") {
					t.Errorf("%s imports %s", path, p)
				}
			}
			if dir == "cloudcontrol" && strings.Contains(string(src), `"AWS::`) {
				t.Errorf("%s has code for one type", path)
			}
		}
	}
}
