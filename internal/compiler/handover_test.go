package compiler_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ssg721/trellis/internal/api"
	"github.com/ssg721/trellis/internal/catalog"
	"github.com/ssg721/trellis/internal/compiler"
	"github.com/ssg721/trellis/internal/compiler/intenttype/builtin"
	"github.com/ssg721/trellis/internal/compiler/resolver"
	"github.com/ssg721/trellis/internal/core"
	"github.com/ssg721/trellis/internal/testdb"
)

// office: a shared network, which waits for something of the intent's own, and
// a shared printer. The desk is private and uses both.
const office = `
      permit:  { type: Test::Permit, properties: { For: "${vars.desk}" } }
      network: { type: Test::Network, share: { key: { name: "${vars.network}" } }, depends_on: [permit], properties: { Name: "${vars.network}", Size: "${vars.size}" }, dimensions: { desk: "${vars.desk}" } }
      printer: { type: Test::Network, share: { key: { name: "${vars.printer}" } }, properties: { Name: "${vars.printer}", Size: 1 } }
      desk:    { type: Test::Desk, properties: { NetworkId: "${network.Id}", PrinterId: "${printer.Id}" } }`

// Two intent types that disagree on which of two shared resources comes
// first, and one that only has the first.
const (
	onlyA  = `      a: { type: Test::A, share: { key: { name: "${vars.network}" } }, properties: { Name: "${vars.network}" } }`
	aThenB = onlyA + `
      b: { type: Test::B, share: { key: { name: "${vars.network}" } }, depends_on: [a], properties: { Name: "${vars.network}" } }`
	bThenA = `      a: { type: Test::A, share: { key: { name: "${vars.network}" } }, depends_on: [b], properties: { Name: "${vars.network}" } }
      b: { type: Test::B, share: { key: { name: "${vars.network}" } }, properties: { Name: "${vars.network}" } }`
)

// graph is a database with the API and the compiler on it, and no cloud: what
// these tests check is who owns what.
type graph struct {
	t    *testing.T
	pool *pgxpool.Pool
	srv  *api.Server
}

func newGraph(t *testing.T) graph {
	t.Helper()
	_, pool := testdb.New(t)
	for name, resources := range map[string]string{"office": office, "only-a": onlyA, "a-then-b": aThenB, "b-then-a": bThenA} {
		src := fmt.Sprintf(`schema: trellis/template@1
name: %s
owners: [platform]
graph_type: test
versions:
  1:
    status: active
    roles: { default: fake }
    vars:
      network: { type: string, default: main }
      printer: { type: string, default: laser }
      size:    { type: integer, default: 10 }
      desk:    { type: string, default: d, dimension: true }
    resources:
%s
    outputs: { network: "${vars.network}" }
`, name, resources)
		_, pub, err := core.LoadTemplate(name+".yaml", []byte(src), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := catalog.Publish(context.Background(), pool, pub); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TRELLIS_PLACEMENT_MAP", "")
	resolvers, err := resolver.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	return graph{t: t, pool: pool, srv: api.NewServer(pool, compiler.New(pool, resolvers, builtin.Compilers(), log), log)}
}

// create makes an intent named after its team. vars is JSON.
func (g graph) create(definition, team, vars string) uuid.UUID {
	g.t.Helper()
	resp, err := g.srv.CreateIntent(context.Background(), api.CreateIntentRequestObject{Body: &api.CreateIntentRequest{
		Definition: definition, Team: team, Name: team, Vars: json.RawMessage(vars)}})
	ok, is := resp.(api.CreateIntent202JSONResponse)
	if err != nil || !is {
		g.t.Fatalf("create %s: %T %+v %v", team, resp, resp, err)
	}
	return ok.Body.Id
}

// remove deletes an intent and returns "" or the code of the refusal.
func (g graph) remove(id uuid.UUID) (string, error) {
	match := g.etag(id)
	resp, err := g.srv.DeleteIntent(context.Background(), api.DeleteIntentRequestObject{Id: id, Params: api.DeleteIntentParams{IfMatch: &match}})
	if refused, is := resp.(api.DeleteIntent409JSONResponse); is {
		return string(refused.Error.Code), err
	}
	if _, is := resp.(api.DeleteIntent202JSONResponse); !is && err == nil {
		err = fmt.Errorf("delete: %T %+v", resp, resp)
	}
	return "", err
}

// replace changes an intent's vars and returns "" or the code of the refusal.
func (g graph) replace(definition, team string, id uuid.UUID, vars string) (string, error) {
	match := g.etag(id)
	resp, err := g.srv.ReplaceIntent(context.Background(), api.ReplaceIntentRequestObject{Id: id, Params: api.ReplaceIntentParams{IfMatch: &match},
		Body: &api.CreateIntentRequest{Definition: definition, Team: team, Name: team, Vars: json.RawMessage(vars)}})
	if refused, is := resp.(api.ReplaceIntent409JSONResponse); is {
		return string(refused.Error.Code), err
	}
	if _, is := resp.(api.ReplaceIntent202JSONResponse); !is && err == nil {
		err = fmt.Errorf("replace: %T %+v", resp, resp)
	}
	return "", err
}

// must fails the test unless the call gave this refusal ("" for none).
func (g graph) must(want string) func(string, error) {
	g.t.Helper()
	return func(code string, err error) {
		g.t.Helper()
		if err != nil || code != want {
			g.t.Fatalf("got %q %v, want %q", code, err, want)
		}
	}
}

func (g graph) etag(id uuid.UUID) string {
	return `"` + g.query(`select generation::text from trellis.intents where id = $1`, id) + `"`
}

// query returns the one text a query gives.
func (g graph) query(sql string, args ...any) string {
	var out *string
	if err := g.pool.QueryRow(context.Background(), sql, args...).Scan(&out); err != nil {
		g.t.Errorf("%s: %v", sql, err)
	}
	if out == nil {
		return ""
	}
	return *out
}

// owners lists each shared node as type/name=team, by name.
func (g graph) owners() string {
	return g.query(`select string_agg(n.properties ->> 'Name' || '=' || i.team, ' ' order by n.type, n.properties ->> 'Name')
		from trellis.node n
		join trellis.node_membership m on m.graph_id = n.graph_id and m.node_id = n.node_id and m.role = 'owner'
		join trellis.intents i on i.id = m.intent_id
		where upper_inf(n.version) and n.identity -> 'key' ? 'share'`)
}

// consistent checks what must hold after every change, however it raced.
func (g graph) consistent() {
	g.t.Helper()
	for what, sql := range map[string]string{
		"live nodes without exactly one owner": `select count(*)::text from trellis.node n where upper_inf(n.version) and 1 <>
			(select count(*) from trellis.node_membership m where m.graph_id = n.graph_id and m.node_id = n.node_id and m.role = 'owner')`,
		"live nodes not written by their owner": `select count(*)::text from trellis.node n
			join trellis.node_membership m on m.graph_id = n.graph_id and m.node_id = n.node_id and m.role = 'owner'
			where upper_inf(n.version) and n.intent_id <> m.intent_id`,
		"members of a node that is gone": `select count(*)::text from trellis.node_membership m where not exists
			(select 1 from trellis.node n where n.graph_id = m.graph_id and n.node_id = m.node_id and upper_inf(n.version))`,
		"live edges to or from a node that is gone": `select count(*)::text from trellis.edge e where upper_inf(e.version) and 2 <>
			(select count(*) from trellis.node n where n.graph_id = e.graph_id and n.node_id in (e.from_node_id, e.to_node_id) and upper_inf(n.version))`,
		"gone nodes that aren't being deleted": `select count(*)::text from trellis.node_status s where s.phase <> 'deleting' and not exists
			(select 1 from trellis.node n where n.graph_id = s.graph_id and n.node_id = s.node_id and upper_inf(n.version))`,
	} {
		if n := g.query(sql); n != "0" {
			g.t.Errorf("%s: %s", what, n)
		}
	}
}

// The first to join becomes the owner. What it needs and how it is found are
// then the new owner's, and the node itself isn't touched.
func TestHandover(t *testing.T) {
	g := newGraph(t)
	a := g.create("office", "a", `{"desk": "a"}`)
	b := g.create("office", "b", `{"desk": "b"}`)
	c := g.create("office", "c", `{"desk": "c"}`)
	network := g.query(`select node_id::text from trellis.node where properties ->> 'Name' = 'main'`)
	status := func() string {
		return g.query(`select s::text from trellis.node_status s where node_id = $1::uuid`, network)
	}
	before := status()

	g.must("")(g.remove(a))
	g.consistent()
	if got := g.owners(); got != "laser=b main=b" {
		t.Fatalf("the first to join must own both: %s", got)
	}
	if after := status(); after != before {
		t.Errorf("a handover must leave the cloud alone:\n  before %s\n  after  %s", before, after)
	}
	if got := g.query(`select dimensions ->> 'desk' from trellis.node where node_id = $1::uuid and upper_inf(version)`, network); got != "b" {
		t.Errorf("the network is found by its new owner's dimensions, not %q", got)
	}
	// The network waited for a's permit. It waits for b's now, or a's could
	// never be deleted.
	if got := g.query(`select string_agg(n.properties ->> 'For', ',') from trellis.edge e join trellis.node n on n.node_id = e.to_node_id and upper_inf(n.version)
		where e.from_node_id = $1::uuid and upper_inf(e.version) and e.intent_id = $2`, network, b); got != "b" {
		t.Errorf("the network must depend on its new owner's permit: %q", got)
	}

	// The new owner may change it, which a consumer can't.
	g.must("SHARED_RESOURCE_CONFLICT")(g.replace("office", "c", c, `{"desk": "c", "size": 20}`))
	g.must("")(g.replace("office", "b", b, `{"desk": "b", "size": 20}`))
	g.consistent()
}

// Only the last to leave closes the node.
func TestLastOneCloses(t *testing.T) {
	g := newGraph(t)
	var ids []uuid.UUID
	for _, team := range []string{"a", "b", "c"} {
		ids = append(ids, g.create("office", team, `{"desk": "`+team+`"}`))
	}
	for i, want := range []string{"laser=b main=b", "laser=c main=c", ""} {
		g.must("")(g.remove(ids[i]))
		g.consistent()
		if got := g.owners(); got != want {
			t.Fatalf("after %d left: %q, want %q", i+1, got, want)
		}
	}
}

// An owner that asks for another resource leaves the old one to the others.
// Two names that swap keep their nodes: nobody leaves anything.
func TestReKey(t *testing.T) {
	g := newGraph(t)
	a := g.create("office", "a", `{"desk": "a", "size": 1}`)
	g.create("office", "b", `{"desk": "b", "size": 1}`)
	nodes := func() string {
		return g.query(`select string_agg(distinct node_id::text, ' ') from trellis.node where type = 'Test::Network'`)
	}
	before := nodes()

	g.must("")(g.replace("office", "a", a, `{"desk": "a", "network": "laser", "printer": "main", "size": 1}`))
	g.consistent()
	if after := nodes(); after != before {
		t.Errorf("swapped names must keep their nodes: %s, was %s", after, before)
	}

	g.must("")(g.replace("office", "a", a, `{"desk": "a", "network": "laser", "printer": "own", "size": 1}`))
	g.consistent()
	if got := g.owners(); got != "laser=a main=b own=a" {
		t.Errorf("after the re-key: %s", got)
	}
}

// Who can't own a node is passed over. If that leaves nobody, the owner
// can't go, and nothing changes.
func TestWhoCanTakeOver(t *testing.T) {
	t.Run("settings the owner changed since", func(t *testing.T) {
		g := newGraph(t)
		a := g.create("office", "a", `{"desk": "a"}`)
		b := g.create("office", "b", `{"desk": "b"}`)
		g.must("")(g.replace("office", "a", a, `{"desk": "a", "size": 20}`))
		g.must("RESOURCE_IN_USE")(g.remove(a))
		g.must("RESOURCE_IN_USE")(g.replace("office", "a", a, `{"desk": "a", "network": "other"}`))
		if got := g.owners(); got != "laser=a main=a" {
			t.Fatalf("a refusal must change nothing: %s", got)
		}

		g.create("office", "c", `{"desk": "c", "size": 20}`)
		g.must("")(g.remove(a))
		g.consistent()
		// Each node goes to the first that fits it: b still fits the printer.
		if got := g.owners(); got != "laser=b main=c" {
			t.Fatalf("b asks for another size: %s", got)
		}
		// Once b asks for what is there, it can own it too.
		g.must("")(g.replace("office", "b", b, `{"desk": "b", "size": 20}`))
		g.must("")(g.remove(uuid.MustParse(g.query(`select id::text from trellis.intents where team = 'c'`))))
		g.consistent()
		if got := g.owners(); got != "laser=b main=b" {
			t.Errorf("after b caught up: %s", got)
		}
	})

	t.Run("a team that may no longer use the target", func(t *testing.T) {
		g := newGraph(t)
		a := g.create("office", "a", `{"desk": "a"}`)
		g.create("office", "b", `{"desk": "b"}`)
		g.create("office", "c", `{"desk": "c"}`)
		g.query(`insert into trellis.team_targets values ('b', '{"account": "somewhere else"}') returning team`)
		g.must("")(g.remove(a))
		if got := g.owners(); got != "laser=c main=c" {
			t.Errorf("b isn't allowed there: %s", got)
		}
	})

	t.Run("an intent with a change still to compile", func(t *testing.T) {
		g := newGraph(t)
		a := g.create("office", "a", `{"desk": "a"}`)
		b := g.create("office", "b", `{"desk": "b"}`)
		g.query(`update trellis.intents set generation = generation + 1 where id = $1 returning team`, b)
		g.must("RESOURCE_IN_USE")(g.remove(a))
		g.create("office", "c", `{"desk": "c"}`)
		g.must("")(g.remove(a))
		if got := g.owners(); got != "laser=c main=c" {
			t.Errorf("b isn't settled: %s", got)
		}
	})

	t.Run("one that would make a loop", func(t *testing.T) {
		g := newGraph(t)
		first := g.create("only-a", "first", `{}`)
		g.create("a-then-b", "ab", `{}`) // owns b, which needs a
		g.create("b-then-a", "ba", `{}`) // would have a need b
		g.query(`insert into trellis.team_targets values ('ab', '{"account": "somewhere else"}') returning team`)
		g.must("RESOURCE_IN_USE")(g.remove(first))
		g.query(`delete from trellis.team_targets returning team`)
		g.must("")(g.remove(first))
		g.consistent()
		if got := g.owners(); got != "main=ab main=ab" {
			t.Errorf("owners: %s", got)
		}
	})
}

// Two vars that name the same shared resource are refused, whoever comes
// first, and say which vars.
func TestSameSharedResourceTwice(t *testing.T) {
	g := newGraph(t)
	const twice = `{"network": "main", "printer": "main", "size": 1}`
	ask := func() string {
		resp, err := g.srv.CreateIntent(context.Background(), api.CreateIntentRequestObject{Body: &api.CreateIntentRequest{
			Definition: "office", Team: "t", Name: "t", Vars: json.RawMessage(twice)}})
		refused, is := resp.(api.CreateIntent409JSONResponse)
		if err != nil || !is {
			t.Fatalf("%T %+v %v", resp, resp, err)
		}
		var fields []string
		for _, d := range refused.Error.Details {
			fields = append(fields, d.Field)
		}
		return string(refused.Error.Code) + " " + strings.Join(fields, " ")
	}
	const want = "SHARED_RESOURCE_CONFLICT vars.network vars.printer"
	if got := ask(); got != want {
		t.Errorf("as the first: %s", got)
	}
	g.create("office", "a", `{"network": "main", "size": 1}`)
	if got := ask(); got != want {
		t.Errorf("as a later one: %s", got)
	}
}

// Everybody comes, changes and goes at the same moment. No request may fail,
// and nothing may be left without an owner.
func TestHandoverRaces(t *testing.T) {
	g := newGraph(t)
	const teams = 12
	for round := range 8 {
		ids := make([]uuid.UUID, teams)
		for i := range ids {
			ids[i] = g.create("office", fmt.Sprintf("t%d-%d", round, i), fmt.Sprintf(`{"desk": "%d-%d"}`, round, i))
		}
		var wg sync.WaitGroup
		for i, id := range ids {
			wg.Add(1)
			go func() {
				defer wg.Done()
				team := fmt.Sprintf("t%d-%d", round, i)
				if i%3 == 0 { // some ask for another network first
					if code, err := g.replace("office", team, id, fmt.Sprintf(`{"desk": "%d-%d", "network": "other-%d"}`, round, i, i%2)); code != "" || err != nil {
						t.Errorf("replace %s: %s %v", team, code, err)
					}
				}
				if i == teams-1 && round%2 == 0 {
					return // one stays
				}
				if code, err := g.remove(id); code != "" || err != nil {
					t.Errorf("delete %s: %s %v", team, code, err)
				}
			}()
		}
		wg.Wait()
		g.consistent()
		want := ""
		if round%2 == 0 {
			want = fmt.Sprintf("laser=t%[1]d-%[2]d main=t%[1]d-%[2]d", round, teams-1)
			if got := g.owners(); got != want {
				t.Fatalf("round %d: the one that stays must own both: %q", round, got)
			}
			g.must("")(g.remove(ids[teams-1]))
		}
		if got := g.owners(); got != "" {
			t.Fatalf("round %d: everybody left, but: %s", round, got)
		}
	}
}

// Teams join while others leave, so an owner that seemed alone may not be by
// the time it closes the network, and a team may join one that just closed.
func TestJoinsAndLeavesRace(t *testing.T) {
	g := newGraph(t)
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range 15 {
				team := fmt.Sprintf("t%d-%d", i, n)
				resp, err := g.srv.CreateIntent(context.Background(), api.CreateIntentRequestObject{Body: &api.CreateIntentRequest{
					Definition: "office", Team: team, Name: team, Vars: json.RawMessage(`{"desk": "` + team + `"}`)}})
				ok, is := resp.(api.CreateIntent202JSONResponse)
				if err != nil || !is {
					t.Errorf("create %s: %+v %v", team, resp, err)
					return
				}
				g.consistent() // at every moment, not only in the end
				if code, err := g.remove(ok.Body.Id); code != "" || err != nil {
					t.Errorf("delete %s: %s %v", team, code, err)
				}
			}
		}()
	}
	wg.Wait()
	g.consistent()
	if got := g.owners(); got != "" {
		t.Errorf("everybody left, but: %s", got)
	}
}
