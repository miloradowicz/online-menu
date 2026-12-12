// Package history writes the history log (SPEC §8) and resolves the ids its entries name for display
// (SPEC §8.5). Entries are written in the transaction of the change they record, cascades linked to
// their cause; the log is append-only, which the database enforces.
package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/miloradowicz/online-tv-menu/server/internal/db/queries"
	"github.com/miloradowicz/online-tv-menu/server/internal/names"
)

// EntityType is what an entry is about. The values are the history table's.
type EntityType string

const (
	Franchise   EntityType = "franchise"
	Store       EntityType = "store"
	Slot        EntityType = "slot"
	Placeholder EntityType = "placeholder"
	TV          EntityType = "tv"
	Request     EntityType = "request"
	Device      EntityType = "device"
	App         EntityType = "app"
	Plan        EntityType = "plan"
)

// Action is what happened (SPEC §8.2).
type Action string

const (
	Created               Action = "created"
	Archived              Action = "archived"
	Unarchived            Action = "unarchived"
	Deleted               Action = "deleted"
	Renamed               Action = "renamed"
	DescriptionChanged    Action = "description_changed"
	Moved                 Action = "moved"
	SlotAssigned          Action = "slot_assigned"
	SlotUnassigned        Action = "slot_unassigned"
	RotationChanged       Action = "rotation_changed"
	LanguageChanged       Action = "language_changed"
	DisplayPathChanged    Action = "display_path_changed"
	LauncherModeChanged   Action = "launcher_mode_changed"
	Registered            Action = "registered"
	Revoked               Action = "revoked"
	CertificateExpired    Action = "certificate_expired"
	CertificateRenewed    Action = "certificate_renewed"
	CertificateReplaced   Action = "certificate_replaced"
	AppUploaded           Action = "app_uploaded"
	Dismissed             Action = "dismissed"
	Undismissed           Action = "undismissed"
	RequestExpired        Action = "request_expired"
	ImageUploaded         Action = "image_uploaded"
	ImageReplaced         Action = "image_replaced"
	ImageRolledBack       Action = "image_rolled_back"
	ImageRemoved          Action = "image_removed"
	PlaceholderSetRemoved Action = "placeholder_set_removed"
	ScheduleChanged       Action = "schedule_changed"
	PlanChanged           Action = "plan_changed"
	Released              Action = "released"
	PendingDiscarded      Action = "pending_discarded"
)

// Actions is every action of SPEC §8.2.
var Actions = []Action{
	Created, Archived, Unarchived, Deleted, Renamed, DescriptionChanged, Moved, SlotAssigned,
	SlotUnassigned, RotationChanged, LanguageChanged, DisplayPathChanged, LauncherModeChanged,
	Registered, Revoked, CertificateExpired, CertificateRenewed, CertificateReplaced, AppUploaded,
	Dismissed, Undismissed, RequestExpired, ImageUploaded, ImageReplaced, ImageRolledBack,
	ImageRemoved, PlaceholderSetRemoved, ScheduleChanged, PlanChanged, Released, PendingDiscarded,
}

// Ref is a reference as entries store it: an id and the name at the time (SPEC §8.5). As an old or
// new value it is JSON {"id", "name"}.
type Ref struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// User is who acted: the signed-in user's Entra object ID and display name at the time. A nil *User
// is the System (SPEC §8.3).
type User Ref

// Entry is one history entry to write (SPEC §8.3).
type Entry struct {
	Action    Action
	Type      EntityType
	Entity    Ref  // the subject; its name after the action (for deleted, its last name)
	Franchise *Ref // the owning franchise; nil for franchise entries
	Store     *Ref // the owning store, for TV entries
	CausedBy  *uuid.UUID
	// Old and New are the values before and after, as JSON: a string (a name, a text), a Ref (a
	// parent, a slot, a plan), or nil for none, which is left out.
	Old, New any
	Details  any // action-specific data, as JSON; nil for none
}

// Write writes e as done by user (nil: the System) at at, through q, which must be the transaction
// of the change e records. It answers the entry's id, for the entries e causes.
func Write(ctx context.Context, q *queries.Queries, at time.Time, user *User, e Entry) (uuid.UUID, error) {
	if e.Action == "" || e.Type == "" || e.Entity.ID == uuid.Nil || e.Entity.Name == "" {
		return uuid.Nil, errors.New("history: an entry needs an action, a type and its subject")
	}
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, err
	}
	p := queries.InsertHistoryParams{
		ID: id, At: at, Action: string(e.Action), EntityType: string(e.Type),
		EntityID: e.Entity.ID, EntityName: e.Entity.Name, EntityNameKey: names.Key(e.Entity.Name),
		CausedBy: e.CausedBy,
	}
	p.FranchiseID, p.FranchiseName = split(e.Franchise)
	p.StoreID, p.StoreName = split(e.Store)
	p.UserID, p.UserName = split((*Ref)(user))
	if p.OldValue, err = asJSON(e.Old); err == nil {
		if p.NewValue, err = asJSON(e.New); err == nil {
			p.Details, err = asJSON(e.Details)
		}
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("history: %s of %s %s: %w", e.Action, e.Type, e.Entity.ID, err)
	}
	if err := q.InsertHistory(ctx, p); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

func split(r *Ref) (*uuid.UUID, *string) {
	if r == nil {
		return nil, nil
	}
	return &r.ID, &r.Name
}

// asJSON is v as JSON; nil, and a nil pointer, is NULL.
func asJSON(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return nil, err
	}
	return b, nil
}
