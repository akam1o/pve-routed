package events

type LinkEventKind string

const (
	LinkEventNew        LinkEventKind = "new"
	LinkEventDelete     LinkEventKind = "delete"
	LinkEventResync     LinkEventKind = "resync"
	LinkEventIncomplete LinkEventKind = "incomplete"
)

// LinkEvent is a read-only notification about a TAP link or subscription
// health. Resync and Incomplete events have no TAP and ask the controller to
// run a full reconciliation.
type LinkEvent struct {
	Kind        LinkEventKind
	TAP         TAP
	Name        string
	Index       int
	Up          bool
	MasterIndex int
	Err         error
}
