package supervisor

import (
	"context"
	"fmt"
	"strings"
)

type carryStorageKey struct{}

type carryStorageCheck struct {
	object  CarryObject
	version string
}

const carryStorageChanged = "carry-over storage configuration changed"

// carryStorageQuery picks the same backend as the core. An explicit carried location
// wins. Otherwise it checks for a live location before falling back to the saved
// backend. Row revisions detect changes even if the settings were subsequently reset.
func carryStorageQuery(objects []CarryObject) string {
	var rows []string
	for i, o := range objects {
		backend, object := o.BackendID, carryLiteral(o.ObjectID)
		if o.Location != nil {
			backend, object = o.Location.BackendID, "NULL::text"
		}
		rows = append(rows, fmt.Sprintf("(%d,%s,%s)", i, carryLiteral(backend), object))
	}
	return `SELECT want.n, concat_ws(':', coalesce(loc.xmin::text, '-'), coalesce(backend.xmin::text, '-')) AS version
FROM (VALUES ` + strings.Join(rows, ",") + `) AS want(n, backend_id, object_id)
LEFT JOIN core.file_object_locations AS loc ON loc.object_id = want.object_id
LEFT JOIN core.storage_backends AS backend ON backend.id = coalesce(loc.storage_backend_id, want.backend_id)`
}

func (p PsqlCarry) StorageVersions(ctx context.Context, objects []CarryObject) ([]string, error) {
	out, stderr, err := p.run(ctx, carrySession+"SELECT version FROM ("+carryStorageQuery(objects)+") AS checked ORDER BY n;\n")
	if err != nil {
		return nil, fmt.Errorf("read storage revisions: %w: %s", err, carryPsqlError(stderr))
	}
	return strings.Fields(out), nil
}
