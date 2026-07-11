package flyway

import (
	"context"
	"database/sql"
)

type Event string

const (
	EventBeforeMigrate  Event = "beforeMigrate"
	EventAfterMigrate   Event = "afterMigrate"
	EventBeforeEach     Event = "beforeEach"
	EventAfterEach      Event = "afterEach"
	EventBeforeValidate Event = "beforeValidate"
	EventAfterValidate  Event = "afterValidate"
	EventBeforeClean    Event = "beforeClean"
	EventAfterClean     Event = "afterClean"
)

// CallbackInfo provides context about the event and target migration (if any) to the callback handler.
type CallbackInfo struct {
	Event         Event
	Version       string
	Script        string
	Description   string
	ExecutionTime int // in milliseconds, applicable for afterEach
}

// Callback is a function signature for Flyway event hooks.
type Callback func(ctx context.Context, conn *sql.Conn, info CallbackInfo) error

// Callbacks holds registers of callbacks for the different events.
type Callbacks struct {
	BeforeMigrate  []Callback
	AfterMigrate   []Callback
	BeforeEach     []Callback
	AfterEach      []Callback
	BeforeValidate []Callback
	AfterValidate  []Callback
	BeforeClean    []Callback
	AfterClean     []Callback
}

// Trigger runs all callbacks registered for a specific event.
func (c *Callbacks) Trigger(ctx context.Context, conn *sql.Conn, event Event, info CallbackInfo) error {
	var list []Callback
	switch event {
	case EventBeforeMigrate:
		list = c.BeforeMigrate
	case EventAfterMigrate:
		list = c.AfterMigrate
	case EventBeforeEach:
		list = c.BeforeEach
	case EventAfterEach:
		list = c.AfterEach
	case EventBeforeValidate:
		list = c.BeforeValidate
	case EventAfterValidate:
		list = c.AfterValidate
	case EventBeforeClean:
		list = c.BeforeClean
	case EventAfterClean:
		list = c.AfterClean
	}

	for _, cb := range list {
		if err := cb(ctx, conn, info); err != nil {
			return err
		}
	}
	return nil
}
