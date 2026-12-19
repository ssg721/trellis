package aws

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"
	"github.com/google/uuid"

	"github.com/ssg721/trellis/provider"
)

// dnsRecord handles AWS::Route53::RecordSet with Route 53's own API.
//
// A DNS record has no tags, and Route 53 has no idempotency token. Its name
// does the work of both: a zone holds one record per name and type, so a
// repeated create can't make a second. A record that is there before the
// first try is somebody else's, and stops the create.
type dnsRecord struct {
	provider.Request
	dns     *route53.Client
	changes *changes
}

func newDNSRecord(p *Provider, s *session, req provider.Request) handler {
	return &dnsRecord{Request: req, dns: s.dns, changes: p.changes}
}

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

// wanted reads the request's properties, which have the names and shapes of
// AWS::Route53::RecordSet in CloudFormation.
func (d *dnsRecord) wanted() (recordKey, types.ResourceRecordSet, error) {
	var p struct {
		types.ResourceRecordSet // the rest have the same names and shapes
		HostedZoneId            string
		Comment                 string
		TTL                     *json.Number // CloudFormation takes "300" too
		ResourceRecords         []string
	}
	dec := json.NewDecoder(strings.NewReader(encode(d.Properties)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return recordKey{}, types.ResourceRecordSet{}, errors.Join(errDNSRecord, err)
	}
	set := p.ResourceRecordSet
	if p.TTL != nil {
		ttl, err := p.TTL.Int64()
		if err != nil {
			return recordKey{}, set, errors.Join(errDNSRecord, err)
		}
		set.TTL = &ttl
	}
	for _, v := range p.ResourceRecords {
		set.ResourceRecords = append(set.ResourceRecords, types.ResourceRecord{Value: &v})
	}
	k := recordKey{plainName(awssdk.ToString(set.Name)), strings.TrimPrefix(p.HostedZoneId, "/hostedzone/"), string(set.Type), awssdk.ToString(set.SetIdentifier)}
	if k.name == "" || k.zone == "" || k.typ == "" {
		return k, set, errDNSRecord
	}
	set.Name = &k.name
	return k, set, nil
}

func (d *dnsRecord) create(ctx context.Context) (provider.Result, error) {
	k, want, err := d.wanted()
	if err != nil {
		return provider.Result{}, err
	}
	if res, waiting, err := d.underWay(ctx, k); waiting || err != nil {
		return res, err
	}
	now, err := d.find(ctx, k)
	if err != nil {
		return provider.Result{}, err
	}
	mayBeOurs := d.Repeat
	if now == nil {
		err := d.change(ctx, k, types.ChangeActionCreate, &want)
		if err == nil {
			return provider.Result{InProgress: true}, nil
		}
		// Refused: perhaps because it exists by now, from an answer that was
		// lost on the way.
		var refused *types.InvalidChangeBatch
		if !errors.As(err, &refused) {
			return provider.Result{}, err
		}
		var again error
		if now, again = d.find(ctx, k); again != nil {
			return provider.Result{}, again
		}
		if now == nil {
			return provider.Result{}, err
		}
		mayBeOurs = true
	}
	if !mayBeOurs || !sameRecord(&want, now) {
		return provider.Result{}, errAlreadyExists
	}
	return recordResult(k, *now), nil
}

func (d *dnsRecord) update(ctx context.Context, id string) (provider.Result, error) {
	k, want, err := d.wanted()
	if err != nil {
		return provider.Result{}, err
	}
	if k != keyOf(id) {
		return provider.Result{}, errReplace
	}
	if res, waiting, err := d.underWay(ctx, k); waiting || err != nil {
		return res, err
	}
	now, err := d.existing(ctx, k)
	if err != nil {
		return provider.Result{}, err
	}
	if sameRecord(&want, now) {
		return recordResult(k, *now), nil
	}
	if err := d.change(ctx, k, types.ChangeActionUpsert, &want); err != nil {
		return provider.Result{}, err
	}
	return provider.Result{InProgress: true}, nil
}

func (d *dnsRecord) read(ctx context.Context, id string) (provider.Result, error) {
	k := keyOf(id)
	now, err := d.existing(ctx, k)
	if err != nil {
		return provider.Result{}, err
	}
	return recordResult(k, *now), nil
}

func (d *dnsRecord) delete(ctx context.Context, id string) (provider.Result, error) {
	k := keyOf(id)
	d.changes.forget(d.NodeID)
	now, err := d.existing(ctx, k)
	if err != nil {
		return provider.Result{}, err
	}
	// Route 53 deletes a record only if it is exactly as described, so one
	// that somebody changes at this moment isn't lost.
	err = d.change(ctx, k, types.ChangeActionDelete, now)
	var refused *types.InvalidChangeBatch
	if !errors.As(err, &refused) {
		return provider.Result{}, err
	}
	after, again := d.find(ctx, k)
	switch {
	case again != nil:
		return provider.Result{}, again
	case after == nil:
		return provider.Result{}, nil // deleted, by a try whose answer was lost
	case !sameRecord(now, after):
		return provider.Result{}, errChanged
	}
	return provider.Result{}, err
}

// existing is find, for a record that should be there.
func (d *dnsRecord) existing(ctx context.Context, k recordKey) (*types.ResourceRecordSet, error) {
	now, err := d.find(ctx, k)
	if err == nil && now == nil {
		err = provider.ErrNotFound
	}
	return now, err
}

// find returns the record, or nil. Route 53 only lists, starting from a name
// and type.
func (d *dnsRecord) find(ctx context.Context, k recordKey) (*types.ResourceRecordSet, error) {
	in := &route53.ListResourceRecordSetsInput{HostedZoneId: &k.zone, StartRecordName: &k.name, StartRecordType: types.RRType(k.typ)}
	if k.set == "" {
		in.MaxItems = awssdk.Int32(1)
	}
	for {
		out, err := d.dns.ListResourceRecordSets(ctx, in)
		var noZone *types.NoSuchHostedZone
		if errors.As(err, &noZone) {
			return nil, nil // no zone, so no record; making one then says why
		}
		if err != nil {
			return nil, err
		}
		for _, r := range out.ResourceRecordSets {
			if plainName(awssdk.ToString(r.Name)) != k.name || string(r.Type) != k.typ {
				return nil, nil // past it
			}
			if awssdk.ToString(r.SetIdentifier) == k.set {
				return &r, nil
			}
		}
		if !out.IsTruncated || k.set == "" {
			return nil, nil
		}
		in.StartRecordName, in.StartRecordType, in.StartRecordIdentifier = out.NextRecordName, out.NextRecordType, out.NextRecordIdentifier
	}
}

// change sends one change, and remembers it until it has reached every DNS
// server.
func (d *dnsRecord) change(ctx context.Context, k recordKey, action types.ChangeAction, r *types.ResourceRecordSet) error {
	out, err := d.dns.ChangeResourceRecordSets(ctx, &route53.ChangeResourceRecordSetsInput{HostedZoneId: &k.zone,
		ChangeBatch: &types.ChangeBatch{Changes: []types.Change{{Action: action, ResourceRecordSet: r}},
			Comment: awssdk.String("trellis " + d.NodeID.String())}})
	if err != nil {
		var why *types.InvalidChangeBatch
		if errors.As(err, &why) && len(why.Messages) > 0 {
			return fmt.Errorf("%w: %s", err, strings.Join(why.Messages, "; "))
		}
		return err
	}
	if action != types.ChangeActionDelete && out.ChangeInfo != nil {
		d.changes.remember(d.NodeID, d.Token, awssdk.ToString(out.ChangeInfo.Id))
	}
	return nil
}

// underWay asks about the change an earlier call with this token made. It is
// done once every Route 53 server answers with it, usually within a minute.
// If this program restarted since, the change is forgotten, and the record
// counts as done: Route 53 had accepted it.
func (d *dnsRecord) underWay(ctx context.Context, k recordKey) (provider.Result, bool, error) {
	id := d.changes.of(d.NodeID, d.Token)
	if id == "" {
		return provider.Result{}, false, nil
	}
	out, err := d.dns.GetChange(ctx, &route53.GetChangeInput{Id: &id})
	var unknown *types.NoSuchChange
	if err != nil && !errors.As(err, &unknown) {
		return provider.Result{}, true, &startedError{err}
	}
	if err == nil && out.ChangeInfo.Status == types.ChangeStatusPending {
		return provider.Result{InProgress: true}, true, nil
	}
	d.changes.forget(d.NodeID)
	now, err := d.existing(ctx, k)
	if err != nil {
		return provider.Result{}, true, err
	}
	return recordResult(k, *now), true, nil
}

// changes remembers the last change of each node that Route 53 is still
// spreading to its servers.
type changes struct {
	mu   sync.Mutex
	last map[uuid.UUID][2]string // token, change id
}

func newChanges() *changes { return &changes{last: map[uuid.UUID][2]string{}} }

func (c *changes) remember(node uuid.UUID, token, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last[node] = [2]string{token, id}
}

func (c *changes) of(node uuid.UUID, token string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last[node][0] != token {
		return ""
	}
	return c.last[node][1]
}

func (c *changes) forget(node uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.last, node)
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
	out, _ := decode(string(raw))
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
		alias["DNSName"] = plainName(text(alias["DNSName"]))
	}
	out["Id"], out["Name"], out["HostedZoneId"], out["Type"] = k.id(), k.name, k.zone, k.typ
	return provider.Result{ExternalID: k.id(), Outputs: out}
}
