package awstest

import (
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The stand-in for Route 53's records. It is strict where Route 53 is: a
// batch is applied whole or not at all, CREATE refuses a record that exists,
// DELETE needs every value to match, a CNAME shares its name with nothing,
// and a change takes a while to reach every server.

type zone struct {
	account, name string
	vpcs          []string // a private zone, if any
	records       []DNSRecord
}

// DNSRecord is one record in a pretend hosted zone.
type DNSRecord struct {
	XMLName       xml.Name  `xml:"ResourceRecordSet"`
	Name          string    `xml:"Name"`
	Type          string    `xml:"Type"`
	SetIdentifier string    `xml:"SetIdentifier,omitempty"`
	Weight        *int64    `xml:"Weight,omitempty"`
	TTL           *int64    `xml:"TTL,omitempty"`
	Values        dnsValues `xml:"ResourceRecords,omitempty"`
	Alias         *DNSAlias `xml:"AliasTarget,omitempty"`
}

// dnsValues is a list of <ResourceRecord><Value>, left out when empty.
type dnsValues []string

type dnsValuesXML struct {
	Records []struct{ Value string } `xml:"ResourceRecord"`
}

func (v dnsValues) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	if len(v) == 0 {
		return nil
	}
	var out dnsValuesXML
	for _, s := range v {
		out.Records = append(out.Records, struct{ Value string }{s})
	}
	return e.EncodeElement(out, start)
}

func (v *dnsValues) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	var in dnsValuesXML
	err := d.DecodeElement(&in, &start)
	for _, r := range in.Records {
		*v = append(*v, r.Value)
	}
	return err
}

// DNSAlias points a record at another AWS resource.
type DNSAlias struct {
	HostedZoneId         string `xml:"HostedZoneId"`
	DNSName              string `xml:"DNSName"`
	EvaluateTargetHealth bool   `xml:"EvaluateTargetHealth"`
}

// AddZone adds a hosted zone.
func (c *Cloud) AddZone(id, account, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.zones[id] = &zone{account: account, name: name + "."}
}

// AddPrivateZone adds a hosted zone that only these VPCs see.
func (c *Cloud) AddPrivateZone(id, account, name string, vpcs ...string) {
	c.AddZone(id, account, name)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.zones[id].vpcs = vpcs
}

// DeleteZone removes a hosted zone and its records.
func (c *Cloud) DeleteZone(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.zones, id)
}

// WithZone runs fn on a zone's records, safely. fn may change them.
func (c *Cloud) WithZone(id string, fn func(*[]DNSRecord)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fn(&c.zones[id].records)
}

// Records lists a zone's records, such as "A www.example.com. 10.0.0.1".
func (c *Cloud) Records(id string) []string {
	var out []string
	c.WithZone(id, func(all *[]DNSRecord) {
		for _, r := range *all {
			out = append(out, r.Type+" "+r.Name+" "+strings.Join(r.Values, ","))
		}
	})
	return out
}

func (c *Cloud) route53(w http.ResponseWriter, r *http.Request, account string, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fail := func(status int, code, message string) {
		w.WriteHeader(status)
		if code == "InvalidChangeBatch" {
			fmt.Fprintf(w, "<InvalidChangeBatch><Messages><Message>%s</Message></Messages><RequestId>r</RequestId></InvalidChangeBatch>", message)
			return
		}
		fmt.Fprintf(w, "<ErrorResponse><Error><Type>Sender</Type><Code>%s</Code><Message>%s</Message></Error><RequestId>r</RequestId></ErrorResponse>", code, message)
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // 2013-04-01/hostedzone/Z1/rrset or 2013-04-01/change/C1
	call := map[string]string{"GET change": "GetChange", "GET hostedzone": "ListResourceRecordSets", "POST hostedzone": "ChangeResourceRecordSets",
		"GET hostedzonesbyname": "ListHostedZonesByName"}[r.Method+" "+parts[1]]
	if call == "ListResourceRecordSets" && len(parts) == 3 {
		call = "GetHostedZone"
	}
	if q := c.refuse[call]; len(q) > 0 {
		c.refuse[call] = q[1:]
		fail(http.StatusBadRequest, q[0], "refused in account "+account)
		return
	}

	if call == "GetChange" {
		n, _ := strconv.Atoi(strings.TrimPrefix(parts[2], "C"))
		if n < 1 || n > len(c.dnsChanges) {
			fail(http.StatusNotFound, "NoSuchChange", "no such change")
			return
		}
		c.changeInfo(w, "GetChangeResponse", n)
		return
	}
	if call == "ListHostedZonesByName" {
		c.zonesByName(w, r.URL.Query(), account)
		return
	}
	z := c.zones[parts[2]]
	if z == nil || z.account != account {
		fail(http.StatusNotFound, "NoSuchHostedZone", "No hosted zone found with ID: "+parts[2])
		return
	}
	if call == "GetHostedZone" {
		vpcs := ""
		for _, v := range z.vpcs {
			vpcs += "<VPC><VPCRegion>us-east-1</VPCRegion><VPCId>" + v + "</VPCId></VPC>"
		}
		fmt.Fprintf(w, "<GetHostedZoneResponse>%s<VPCs>%s</VPCs></GetHostedZoneResponse>", z.xml(parts[2]), vpcs)
		return
	}
	if call == "ListResourceRecordSets" {
		z.list(w, r)
		return
	}

	var batch struct {
		Changes []struct {
			Action string
			Record DNSRecord `xml:"ResourceRecordSet"`
		} `xml:"ChangeBatch>Changes>Change"`
	}
	if err := xml.Unmarshal(body, &batch); err != nil {
		fail(http.StatusBadRequest, "InvalidInput", err.Error())
		return
	}
	next, done := slices.Clone(z.records), ""
	for _, ch := range batch.Changes {
		var problem string
		if next, problem = z.apply(next, ch.Action, ch.Record); problem != "" {
			fail(http.StatusBadRequest, "InvalidChangeBatch", problem)
			return
		}
		done += ch.Action + " " + ch.Record.Type + ","
	}
	z.records = next
	c.dnsChanges = append(c.dnsChanges, dnsChange{strings.TrimSuffix(done, ","), time.Now().Add(c.Takes)})
	if c.drop[call] > 0 {
		c.drop[call]--
		panic(http.ErrAbortHandler)
	}
	c.changeInfo(w, "ChangeResourceRecordSetsResponse", len(c.dnsChanges))
}

type dnsChange struct {
	what  string
	ready time.Time
}

// DNSChanges lists every accepted batch, such as "CREATE A".
func (c *Cloud) DNSChanges() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, ch := range c.dnsChanges {
		out = append(out, ch.what)
	}
	return out
}

func (c *Cloud) changeInfo(w http.ResponseWriter, root string, n int) {
	status := "INSYNC"
	if time.Now().Before(c.dnsChanges[n-1].ready) {
		status = "PENDING"
	}
	fmt.Fprintf(w, "<%s><ChangeInfo><Id>/change/C%d</Id><Status>%s</Status><SubmittedAt>2026-01-01T00:00:00Z</SubmittedAt></ChangeInfo></%s>", root, n, status, root)
}

// written is a name as Route 53 writes it.
func written(name string) string {
	return strings.ReplaceAll(strings.TrimSuffix(strings.ToLower(name), ".")+".", "*", `\052`)
}

func (z *zone) apply(records []DNSRecord, action string, r DNSRecord) ([]DNSRecord, string) {
	r.Name, r.XMLName = written(r.Name), xml.Name{}
	if r.Alias != nil {
		r.Alias.DNSName = written(r.Alias.DNSName)
	}
	what := fmt.Sprintf("[name='%s', type='%s']", r.Name, r.Type)
	if r.Name != z.name && !strings.HasSuffix(r.Name, "."+z.name) {
		return nil, "RRSet with DNS name " + r.Name + " is not permitted in zone " + z.name
	}
	at := slices.IndexFunc(records, func(x DNSRecord) bool {
		return x.Name == r.Name && x.Type == r.Type && x.SetIdentifier == r.SetIdentifier
	})
	if action == "DELETE" {
		if at < 0 {
			return nil, "Tried to delete resource record set " + what + " but it was not found"
		}
		if !reflect.DeepEqual(records[at], r) {
			return nil, "Tried to delete resource record set " + what + " but the values provided do not match the current values"
		}
		return slices.Delete(slices.Clone(records), at, at+1), ""
	}
	if at >= 0 && action == "CREATE" {
		return nil, "Tried to create resource record set " + what + " but it already exists"
	}
	for _, x := range records {
		if x.Name == r.Name && x.Type != r.Type && (x.Type == "CNAME" || r.Type == "CNAME") {
			return nil, "RRSet of type CNAME with DNS name " + r.Name + " is not permitted as it conflicts with other records"
		}
	}
	if (len(r.Values) == 0) == (r.Alias == nil) || r.Alias == nil && r.TTL == nil {
		return nil, "Invalid request: expected exactly one of AliasTarget or all of TTL, and ResourceRecords"
	}
	records = slices.Clone(records)
	if at >= 0 {
		records[at] = r
	} else {
		records = append(records, r)
	}
	slices.SortFunc(records, compareRecords)
	return records, ""
}

// compareRecords sorts as Route 53 does: by name from the right, then type.
func compareRecords(a, b DNSRecord) int {
	return strings.Compare(sortKey(a.Name, a.Type, a.SetIdentifier), sortKey(b.Name, b.Type, b.SetIdentifier))
}

func sortKey(name, typ, set string) string {
	labels := strings.Split(strings.TrimSuffix(name, "."), ".")
	slices.Reverse(labels)
	return strings.Join(labels, ".") + ".\x00" + typ + "\x00" + set
}

func (z *zone) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from := sortKey(written(q.Get("name")), q.Get("type"), q.Get("identifier"))
	limit := 2 // small, so that paging is used
	if n, err := strconv.Atoi(q.Get("maxitems")); err == nil {
		limit = n
	}
	var page []DNSRecord
	next := ""
	for _, rec := range z.records {
		if sortKey(rec.Name, rec.Type, rec.SetIdentifier) < from {
			continue
		}
		if len(page) == limit {
			next = fmt.Sprintf("<NextRecordName>%s</NextRecordName><NextRecordType>%s</NextRecordType>", rec.Name, rec.Type)
			if rec.SetIdentifier != "" {
				next += "<NextRecordIdentifier>" + rec.SetIdentifier + "</NextRecordIdentifier>"
			}
			break
		}
		page = append(page, rec)
	}
	body, _ := xml.Marshal(page)
	fmt.Fprintf(w, "<ListResourceRecordSetsResponse><ResourceRecordSets>%s</ResourceRecordSets><IsTruncated>%t</IsTruncated><MaxItems>%d</MaxItems>%s</ListResourceRecordSetsResponse>",
		body, next != "", limit, next)
}

func (z *zone) xml(id string) string {
	return fmt.Sprintf("<HostedZone><Id>/hostedzone/%s</Id><Name>%s</Name><CallerReference>r</CallerReference><Config><PrivateZone>%t</PrivateZone></Config></HostedZone>", id, z.name, len(z.vpcs) > 0)
}

func (c *Cloud) zonesByName(w http.ResponseWriter, q url.Values, account string) {
	var ids []string
	for id, z := range c.zones {
		if z.account == account && z.name+id >= written(q.Get("dnsname"))+q.Get("hostedzoneid") {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b string) int { return strings.Compare(c.zones[a].name+a, c.zones[b].name+b) })
	next := ""
	if len(ids) > 1 { // one to a page, so that paging is used
		next = "<NextDNSName>" + c.zones[ids[1]].name + "</NextDNSName><NextHostedZoneId>" + ids[1] + "</NextHostedZoneId>"
		ids = ids[:1]
	}
	out := ""
	for _, id := range ids {
		out += c.zones[id].xml(id)
	}
	fmt.Fprintf(w, "<ListHostedZonesByNameResponse><HostedZones>%s</HostedZones><IsTruncated>%t</IsTruncated><MaxItems>1</MaxItems>%s</ListHostedZonesByNameResponse>", out, next != "", next)
}
