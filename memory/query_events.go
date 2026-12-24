// QueryOptions and EventReference define the time, type, and ordering rules
// shared by memory recall read paths.
package memory

import (
	"errors"
	"sort"

	"github.com/SpellingDragon/tagent/api/event"
)

// QueryOrderByAsc and QueryOrderByDesc are the two orderings a query names:
// oldest first and newest first. An empty OrderBy runs as the ascending
// default, and any other value is refused with ErrQueryOrder.
const (
	QueryOrderByAsc  = "timestamp_asc"
	QueryOrderByDesc = "timestamp_desc"
)

// ErrQueryOrder reports a query that names an order other than the two
// declared ones.
var ErrQueryOrder = errors.New("memory: query names an unknown order")

// ErrQueryPaging reports a query carrying a negative offset or limit.
var ErrQueryPaging = errors.New("memory: query carries a negative offset or limit")

// QueryOptions is the filter one event query runs under: the partitions it may
// scan, the time window in Unix milliseconds, the event types and the keyword
// it narrows to, and the page it asks for. Both time bounds are inclusive; a
// zero bound leaves that side open.
type QueryOptions struct {
	// PartitionID filters to one partition; zero means it names none.
	PartitionID int
	// PartitionIDs filters to the given partitions and takes precedence over
	// PartitionID. Both fields empty means no partition is scanned.
	PartitionIDs []int
	// EventTypes restricts the query to the given frozen event types; empty
	// means every type.
	EventTypes []string
	// StartTime is the inclusive lower time bound in Unix milliseconds; zero
	// leaves the lower side open.
	StartTime int64
	// EndTime is the inclusive upper time bound in Unix milliseconds; zero
	// leaves the upper side open.
	EndTime int64
	// Limit is the page bound: zero means the page is unbounded.
	Limit int
	// Offset skips that many events of the totally ordered result before the
	// page is cut.
	Offset int
	// OrderBy names the ordering, one of QueryOrderByAsc and
	// QueryOrderByDesc; empty runs as the ascending default.
	OrderBy string
	// Keyword matches the stored summary or content case-insensitively;
	// empty narrows nothing.
	Keyword string
}

// Validate returns ErrQueryOrder for an undeclared order or ErrQueryPaging for
// a negative offset or limit.
func (o QueryOptions) Validate() error {
	switch o.OrderBy {
	case "", QueryOrderByAsc, QueryOrderByDesc:
	default:
		return ErrQueryOrder
	}
	if o.Offset < 0 || o.Limit < 0 {
		return ErrQueryPaging
	}
	return nil
}

// MatchesReference reports whether ref satisfies the millisecond time bounds
// and event type filters stated by these options.
func (o QueryOptions) MatchesReference(ref EventReference) bool {
	if o.StartTime > 0 && ref.Timestamp < o.StartTime {
		return false
	}
	if o.EndTime > 0 && ref.Timestamp > o.EndTime {
		return false
	}
	if len(o.EventTypes) > 0 && !typeAdmitted(o.EventTypes, ref.Type) {
		return false
	}
	return true
}

// OrderAndPage sorts matched references under the total order (Timestamp, Key)
// in the direction named by OrderBy and slices the requested Offset/Limit page.
func (o QueryOptions) OrderAndPage(matched []EventReference) []EventReference {
	descending := o.OrderBy == QueryOrderByDesc
	sort.Slice(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if a.Timestamp != b.Timestamp {
			if descending {
				return a.Timestamp > b.Timestamp
			}
			return a.Timestamp < b.Timestamp
		}
		if descending {
			return a.Key > b.Key
		}
		return a.Key < b.Key
	})
	if o.Offset > 0 {
		if o.Offset >= len(matched) {
			return []EventReference{}
		}
		matched = matched[o.Offset:]
	}
	if o.Limit > 0 && o.Limit < len(matched) {
		matched = matched[:o.Limit]
	}
	if matched == nil {
		return []EventReference{}
	}
	return matched
}

// EventReference is the light reference one query answers with: the canonical
// key of the event and the small rendering subset of it, carrying no body text.
type EventReference struct {
	// Key is the canonical identity of the event, in its hex form.
	Key event.EventID
	// PartitionID is the partition the event is filed under.
	PartitionID int
	// Type is the frozen event type of the event.
	Type string
	// Summary is the stored summary of the event, which is not the full text.
	Summary string
	// Timestamp is the event time in Unix milliseconds.
	Timestamp int64
}

// typeAdmitted reports whether an event type is among the types the query
// restricts to.
func typeAdmitted(types []string, eventType string) bool {
	for _, admitted := range types {
		if admitted == eventType {
			return true
		}
	}
	return false
}
