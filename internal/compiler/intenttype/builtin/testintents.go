//go:build testintents

package builtin

import "github.com/ssg721/trellis/test/intents/s3buckets"

// The exit checks build the programs with this tag, to run the intent types
// in test/intents. A normal build has none of them.
func init() { compilers["s3-buckets@1"] = s3buckets.V1{} }
