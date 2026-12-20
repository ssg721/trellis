package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestEndpointAccountUniqueness(t *testing.T) {
	e := startEndpoint(t)
	const n = 6
	var wg sync.WaitGroup
	responses := make([]response, n)
	bodies := make([]string, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		bodies[i] = strings.Replace(sqsEndpoint, `"name":"sqs"`, fmt.Sprintf(`"name":"sqs-%d"`, i), 1)
		wg.Add(1)
		go func(i int) { defer wg.Done(); <-start; responses[i] = e.post(bodies[i]) }(i)
	}
	close(start)
	wg.Wait()
	winner := -1
	for i, r := range responses {
		if r.status == http.StatusAccepted {
			if winner >= 0 {
				t.Fatal("concurrent duplicate intents created")
			}
			winner = i
		} else {
			r.wantError(t, http.StatusConflict, "IDEMPOTENCY_CONFLICT")
		}
	}
	if winner < 0 {
		t.Fatal("no intent created")
	}
	id := responses[winner].str("id")
	e.post(bodies[winner]).want(t, http.StatusOK)
	// Same account key conflicts across regions and teams.
	e.post(strings.Replace(sqsEndpoint, "us-east-1", "us-west-2", -1)).wantError(t, http.StatusConflict, "IDEMPOTENCY_CONFLICT")
	e.post(strings.Replace(sqsEndpoint, `"team":"payments"`, `"team":"billing"`, 1)).wantError(t, http.StatusConflict, "IDEMPOTENCY_CONFLICT")
	// Different accounts and organizations get distinct keys.
	e.post(strings.Replace(strings.Replace(sqsEndpoint, "111111111111", "222222222222", 1), `"name":"sqs"`, `"name":"other-account"`, 1)).want(t, http.StatusAccepted)
	e.post(strings.Replace(strings.Replace(sqsEndpoint, "test-org", "other-org", 1), `"name":"sqs"`, `"name":"other-org"`, 1)).want(t, http.StatusAccepted)
	// Uniqueness inputs cannot change on the existing intent.
	e.doWith(http.MethodPut, "/v1/intents/"+id, `"1"`, strings.Replace(bodies[winner], "test-org", "changed-org", 1)).wantError(t, http.StatusBadRequest, "IMMUTABLE_FIELD", "vars.orgId")
	e.doWith(http.MethodDelete, "/v1/intents/"+id, `"1"`, "").want(t, http.StatusAccepted)
	e.post(sqsEndpoint).wantError(t, http.StatusConflict, "IDEMPOTENCY_CONFLICT")
	// Simulate completed reconciliation; deletion releases the key.
	e.sql(`update trellis.intents set deleted_at = now() where id = '` + id + `'`)
	e.post(sqsEndpoint).want(t, http.StatusAccepted)
}
