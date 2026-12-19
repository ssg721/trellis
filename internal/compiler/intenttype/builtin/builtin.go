// Package builtin lists the compilers this build of Trellis carries. Every
// program that compiles (trellis-api, trellis-compiler) and the publishing
// tool (trellis-template) use the same list.
package builtin

import (
	"maps"

	"github.com/ssg721/trellis/internal/compiler/intenttype"
)

// compilers by name and version, such as "s3-buckets@1". None yet: the
// templates/ in use list their resources. testintents.go adds the tests'.
var compilers = intenttype.Registry{}

// Compilers returns every registered compiler by name and version. A
// published version keeps its compiler: add new versions, never remove one
// that intents still use.
func Compilers() intenttype.Registry { return maps.Clone(compilers) }
