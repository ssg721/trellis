package route53

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/props"
)

// recordKey identifies a record: Route 53 keeps one per zone, name, type and,
// for weighted and similar records, set identifier.
type recordKey struct{ name, zone, typ, set string }

// The id has the same form as AWS's own for this type.
func (k recordKey) id() string {
	id := k.name + "|" + k.zone + "|" + k.typ
	if k.set != "" {
		id += "|" + k.set
	}
	return id
}

func keyOf(id string) recordKey {
	parts := append(strings.SplitN(id, "|", 4), "", "", "")
	return recordKey{parts[0], parts[1], parts[2], parts[3]}
}

// plainName is a DNS name in one form: lower case, no dot at the end, and *
// not written as Route 53 writes it.
func plainName(name string) string {
	return strings.TrimSuffix(strings.ReplaceAll(strings.ToLower(name), `\052`, "*"), ".")
}

// sameRecord compares two records, whatever the order of their values.
func sameRecord(a, b *types.ResourceRecordSet) bool {
	if a == nil || b == nil {
		return a == b
	}
	form := func(r types.ResourceRecordSet) []byte {
		r.Name = awssdk.String(plainName(awssdk.ToString(r.Name)))
		if r.AliasTarget != nil {
			alias := *r.AliasTarget
			alias.DNSName = awssdk.String(plainName(awssdk.ToString(alias.DNSName)))
			r.AliasTarget = &alias
		}
		r.ResourceRecords = slices.Clone(r.ResourceRecords)
		slices.SortFunc(r.ResourceRecords, func(x, y types.ResourceRecord) int {
			return strings.Compare(awssdk.ToString(x.Value), awssdk.ToString(y.Value))
		})
		if len(r.ResourceRecords) == 0 {
			r.ResourceRecords = nil
		}
		b, _ := json.Marshal(r)
		return b
	}
	return bytes.Equal(form(*a), form(*b))
}

// recordResult gives the record's settings as outputs, in the form the
// request has them.
func recordResult(k recordKey, now types.ResourceRecordSet) provider.Result {
	raw, _ := json.Marshal(now)
	out, _ := props.Decode(string(raw))
	maps.DeleteFunc(out, func(_ string, v any) bool { return v == nil || v == "" })
	delete(out, "ResourceRecords")
	if len(now.ResourceRecords) > 0 {
		values := []any{}
		for _, r := range now.ResourceRecords {
			values = append(values, awssdk.ToString(r.Value))
		}
		out["ResourceRecords"] = values
	}
	if alias, ok := out["AliasTarget"].(map[string]any); ok {
		alias["DNSName"] = plainName(props.Text(alias["DNSName"]))
	}
	out["Id"], out["Name"], out["HostedZoneId"], out["Type"] = k.id(), k.name, k.zone, k.typ
	return provider.Result{ExternalID: k.id(), Outputs: out}
}
