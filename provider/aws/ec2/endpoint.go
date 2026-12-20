package ec2

import (
	"strings"

	"github.com/ssg721/trellis/provider/aws/internal/props"
)

// AddEndpointName adds DnsName and DnsHostedZoneId to a VPC endpoint: its name
// for the whole region, in the two parts an alias record needs. AWS lists it
// as "<zone id>:<name>" among names for one zone each, which are longer.
func AddEndpointName(now map[string]any) {
	entries, _ := now["DnsEntries"].([]any)
	best := ""
	for _, e := range entries {
		zone, name, ok := strings.Cut(props.Text(e), ":")
		if !ok || !strings.HasPrefix(name, "vpce-") || best != "" && len(name) >= len(best) {
			continue
		}
		best = name
		now["DnsName"], now["DnsHostedZoneId"] = name, zone
	}
}
