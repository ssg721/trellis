package route53

import (
	"sync"

	"github.com/google/uuid"
)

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
