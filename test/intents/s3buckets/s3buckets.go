// Package s3buckets is the compiler of the s3-buckets intent type
// (test/intents/s3-buckets.yaml), which only the tests use: one service's private S3 buckets, each
// writing its access logs to a log bucket that every service naming it
// shares.
package s3buckets

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/ssg721/trellis/internal/compiler/intenttype"
	"github.com/ssg721/trellis/internal/core"
)

// V1 compiles s3-buckets@1. Its template lists no resources, so it
// overrides Resources and Outputs; Validate stays DefaultCompiler's.
type V1 struct{ intenttype.DefaultCompiler }

// Resources overrides DefaultCompiler.Resources:
//   - logs: the shared access-log bucket, keyed on its name (log_bucket);
//   - logs_policy: its policy, letting S3 write access logs into it;
//   - bucket_<name>: one per entry of buckets, keyed by the entry's name,
//     not its position, so removing one entry removes only its bucket.
func (V1) Resources(in intenttype.Input) (map[string]core.CompiledResource, error) {
	buckets, names, err := bucketsOf(in)
	if err != nil {
		return nil, err
	}
	resources := map[string]core.CompiledResource{
		"logs": {
			Type:  "AWS::S3::Bucket",
			Role:  "logs",
			Share: map[string]any{"key": map[string]any{"name": "${vars.log_bucket}"}},
			Properties: map[string]any{
				"BucketName":                     "${vars.log_bucket}",
				"PublicAccessBlockConfiguration": blockPublicAccess(),
				"LifecycleConfiguration":         expireAfter("${vars.log_retention_days}"),
			},
		},
		"logs_policy": {
			Type:  "AWS::S3::BucketPolicy",
			Role:  "logs",
			Share: map[string]any{"key": map[string]any{"bucket": "${vars.log_bucket}"}},
			Properties: map[string]any{
				"Bucket": "${logs.BucketName}",
				"PolicyDocument": map[string]any{
					"Version": "2012-10-17",
					"Statement": []any{map[string]any{
						"Sid":       "S3ServerAccessLogs",
						"Effect":    "Allow",
						"Principal": map[string]any{"Service": "logging.s3.amazonaws.com"},
						"Action":    "s3:PutObject",
						"Resource":  "${logs.Arn}/*",
					}},
				},
			},
		},
	}

	for _, name := range names {
		spec, ok := buckets[name].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("vars.buckets.%s is %T, want an object", name, buckets[name])
		}
		rname := resourceName(name)
		if _, taken := resources[rname]; taken {
			return nil, fmt.Errorf("two buckets map to the resource name %s", rname)
		}
		versioning := "Enabled"
		if on, ok := spec["versioning"].(bool); ok && !on {
			versioning = "Suspended"
		}
		days, ok := spec["retention_days"].(json.Number)
		if !ok {
			return nil, fmt.Errorf("vars.buckets.%s.retention_days is %T, want a number", name, spec["retention_days"])
		}
		resources[rname] = core.CompiledResource{
			Type: "AWS::S3::Bucket",
			Role: "data",
			Properties: map[string]any{
				// Bucket names are global: the service, the bucket, the region.
				"BucketName":                     "${vars.service}-" + name + "-${resolved.data.region}",
				"PublicAccessBlockConfiguration": blockPublicAccess(),
				"VersioningConfiguration":        map[string]any{"Status": versioning},
				"LifecycleConfiguration":         expireAfter(days),
				"LoggingConfiguration": map[string]any{
					"DestinationBucketName": "${logs.BucketName}",
					"LogFilePrefix":         "${vars.service}/" + name + "/",
				},
			},
		}
	}
	return resources, nil
}

// Outputs overrides DefaultCompiler.Outputs: the template declares only
// their schemas. bucket_arns has each bucket's ARN by the entry's name.
func (V1) Outputs(in intenttype.Input, resources map[string]core.CompiledResource) (map[string]any, error) {
	_, names, err := bucketsOf(in)
	if err != nil {
		return nil, err
	}
	arns := map[string]any{}
	for _, name := range names {
		arns[name] = "${" + resourceName(name) + ".Arn}"
	}
	return map[string]any{"bucket_arns": arns, "log_bucket_arn": "${logs.Arn}"}, nil
}

// bucketsOf returns vars.buckets and its entry names, sorted.
func bucketsOf(in intenttype.Input) (map[string]any, []string, error) {
	buckets, ok := in.Vars["buckets"].(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("vars.buckets is %T, want an object", in.Vars["buckets"])
	}
	names := make([]string, 0, len(buckets))
	for name := range buckets {
		names = append(names, name)
	}
	sort.Strings(names)
	return buckets, names, nil
}

// resourceName is the resource of one entry of buckets. The contract allows
// lowercase letters, digits and '-' in a name, so it is safe in a string
// and gives a unique resource name.
func resourceName(entry string) string {
	return "bucket_" + strings.ReplaceAll(entry, "-", "_")
}

func blockPublicAccess() map[string]any {
	return map[string]any{"BlockPublicAcls": true, "BlockPublicPolicy": true, "IgnorePublicAcls": true, "RestrictPublicBuckets": true}
}

func expireAfter(days any) map[string]any {
	return map[string]any{"Rules": []any{map[string]any{"Id": "expire", "Status": "Enabled", "ExpirationInDays": days}}}
}
