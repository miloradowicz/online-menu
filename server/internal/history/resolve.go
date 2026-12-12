package history

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"

	"github.com/miloradowicz/online-tv-menu/server/internal/db/queries"
)

// Kind is what a reference names, for looking up its current name. Each milestone adds its own.
type Kind int

const (
	KindFranchise Kind = iota
	KindStore
	KindUser
)

// Lookup gathers the ids a page of entries names, by kind, then answers their current names in one
// query per kind (SPEC §8.5).
type Lookup map[Kind]map[uuid.UUID]struct{}

// Add notes r's id as one to look up; a nil r is ignored.
func (l Lookup) Add(kind Kind, r *Ref) {
	if r == nil {
		return
	}
	if l[kind] == nil {
		l[kind] = map[uuid.UUID]struct{}{}
	}
	l[kind][r.ID] = struct{}{}
}

// Current is the current names of the ids looked up, by kind; an id missing is deleted.
type Current map[Kind]map[uuid.UUID]string

// Names looks up the current names of every id added.
func (l Lookup) Names(ctx context.Context, q *queries.Queries) (Current, error) {
	c := Current{}
	for kind, set := range l {
		ids := slices.Collect(maps.Keys(set))
		found := map[uuid.UUID]string{}
		var err error
		switch kind {
		case KindFranchise:
			err = collect(ctx, found, ids, q.FranchiseNames, func(r queries.FranchiseNamesRow) (uuid.UUID, string) { return r.ID, r.Name })
		case KindStore:
			err = collect(ctx, found, ids, q.StoreNames, func(r queries.StoreNamesRow) (uuid.UUID, string) { return r.ID, r.Name })
		case KindUser:
			err = collect(ctx, found, ids, q.UserNames, func(r queries.UserNamesRow) (uuid.UUID, string) { return r.ID, r.Name })
		default:
			err = fmt.Errorf("history: no lookup for kind %d", kind)
		}
		if err != nil {
			return nil, err
		}
		c[kind] = found
	}
	return c, nil
}

func collect[R any](ctx context.Context, into map[uuid.UUID]string, ids []uuid.UUID,
	query func(context.Context, []uuid.UUID) ([]R, error), row func(R) (uuid.UUID, string)) error {
	rows, err := query(ctx, ids)
	for _, r := range rows {
		id, name := row(r)
		into[id] = name
	}
	return err
}

// Resolved is a reference as the GUI shows it (SPEC §8.5): the name recorded, the current name when
// it was renamed since, or deleted. A user is never deleted: one not found is shown as recorded.
type Resolved struct {
	Ref
	Now     string // the current name, when it differs from the one recorded
	Deleted bool   // the entity is gone: no link, marked deleted
}

// Resolve resolves r against the current names.
func (c Current) Resolve(kind Kind, r Ref) Resolved {
	name, live := c[kind][r.ID]
	switch {
	case !live:
		return Resolved{Ref: r, Deleted: kind != KindUser}
	case name != r.Name:
		return Resolved{Ref: r, Now: name}
	}
	return Resolved{Ref: r}
}
