package route53

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	awssdk "github.com/aws/aws-sdk-go-v2/aws"
	sdk "github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/ssg721/trellis/provider"
	"github.com/ssg721/trellis/provider/aws/internal/awserr"
	"github.com/ssg721/trellis/provider/aws/internal/props"
)

// record is one request on one DNS record.
type record struct {
	provider.Request
	dns     *sdk.Client
	changes *changes
}

// wanted reads the request's properties, which have the names and shapes of
// AWS::Route53::RecordSet in CloudFormation.
func (d *record) wanted() (recordKey, types.ResourceRecordSet, error) {
	var p struct {
		types.ResourceRecordSet // the rest have the same names and shapes
		HostedZoneId            string
		Comment                 string
		TTL                     *json.Number // CloudFormation takes "300" too
		ResourceRecords         []string
	}
	if err := props.Into(d.Properties, &p); err != nil {
		return recordKey{}, types.ResourceRecordSet{}, errors.Join(errRecord, err)
	}
	set := p.ResourceRecordSet
	if p.TTL != nil {
		ttl, err := p.TTL.Int64()
		if err != nil {
			return recordKey{}, set, errors.Join(errRecord, err)
		}
		set.TTL = &ttl
	}
	for _, v := range p.ResourceRecords {
		set.ResourceRecords = append(set.ResourceRecords, types.ResourceRecord{Value: &v})
	}
	k := recordKey{plainName(awssdk.ToString(set.Name)), strings.TrimPrefix(p.HostedZoneId, "/hostedzone/"), string(set.Type), awssdk.ToString(set.SetIdentifier)}
	if k.name == "" || k.zone == "" || k.typ == "" {
		return k, set, errRecord
	}
	set.Name = &k.name
	return k, set, nil
}

func (d *record) create(ctx context.Context) (provider.Result, error) {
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
		return provider.Result{}, awserr.ErrAlreadyExists
	}
	return recordResult(k, *now), nil
}

func (d *record) update(ctx context.Context, id string) (provider.Result, error) {
	k, want, err := d.wanted()
	if err != nil {
		return provider.Result{}, err
	}
	if k != keyOf(id) {
		return provider.Result{}, awserr.ErrReplace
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

func (d *record) read(ctx context.Context, id string) (provider.Result, error) {
	k := keyOf(id)
	now, err := d.existing(ctx, k)
	if err != nil {
		return provider.Result{}, err
	}
	return recordResult(k, *now), nil
}

func (d *record) delete(ctx context.Context, id string) (provider.Result, error) {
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
func (d *record) existing(ctx context.Context, k recordKey) (*types.ResourceRecordSet, error) {
	now, err := d.find(ctx, k)
	if err == nil && now == nil {
		err = provider.ErrNotFound
	}
	return now, err
}

// find returns the record, or nil. Route 53 only lists, starting from a name
// and type.
func (d *record) find(ctx context.Context, k recordKey) (*types.ResourceRecordSet, error) {
	in := &sdk.ListResourceRecordSetsInput{HostedZoneId: &k.zone, StartRecordName: &k.name, StartRecordType: types.RRType(k.typ)}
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
func (d *record) change(ctx context.Context, k recordKey, action types.ChangeAction, r *types.ResourceRecordSet) error {
	out, err := d.dns.ChangeResourceRecordSets(ctx, &sdk.ChangeResourceRecordSetsInput{HostedZoneId: &k.zone,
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
func (d *record) underWay(ctx context.Context, k recordKey) (provider.Result, bool, error) {
	id := d.changes.of(d.NodeID, d.Token)
	if id == "" {
		return provider.Result{}, false, nil
	}
	out, err := d.dns.GetChange(ctx, &sdk.GetChangeInput{Id: &id})
	var unknown *types.NoSuchChange
	if err != nil && !errors.As(err, &unknown) {
		return provider.Result{}, true, &awserr.Started{Cause: err}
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
