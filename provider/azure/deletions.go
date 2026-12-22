package azure

import (
	"sync"

	"github.com/ssg721/trellis/provider/azure/arm"
)

// deletions are the deletes Azure is still working on, by token.
type deletions struct{ open sync.Map }

func (d *deletions) keep(token string, del *arm.Deletion) { d.open.Store(token, del) }

func (d *deletions) take(token string) *arm.Deletion {
	del, ok := d.open.LoadAndDelete(token)
	if !ok {
		return nil
	}
	return del.(*arm.Deletion)
}
