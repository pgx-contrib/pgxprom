package pgxprom

import (
	"context"
	"slices"
	"strings"
)

// Event represents a pgx trace event passed to [Filter] functions.
//
// Valid Message values are "Query" (emitted by TraceQueryStart) and
// "BatchQuery" (emitted by TraceBatchQuery and TraceBatchEnd).
type Event struct {
	Message string
	SQL     string
}

// Filter determines whether an event should be recorded.
// Returning false skips the event from counters and histograms.
type Filter func(ctx context.Context, event Event) bool

// WithFilter registers a [Filter] predicate. Every registered filter must
// return true for an event to be recorded. Passing nil is ignored.
func WithFilter(fn Filter) QueryOption {
	return func(c *queryConfig) {
		if fn != nil {
			c.filters = append(c.filters, fn)
		}
	}
}

// Accept registers a [Filter] that records only events matching fn.
func Accept(fn Filter) QueryOption {
	return WithFilter(fn)
}

// Ignore registers a [Filter] that skips events matching fn.
func Ignore(fn Filter) QueryOption {
	if fn == nil {
		return nil
	}
	return WithFilter(func(ctx context.Context, event Event) bool {
		return !fn(ctx, event)
	})
}

// AcceptEvent records only events whose message matches one of messages.
func AcceptEvent(messages ...string) QueryOption {
	allowed := slices.Clone(messages)
	return WithFilter(func(_ context.Context, event Event) bool {
		return slices.Contains(allowed, event.Message)
	})
}

// IgnoreEvent skips events whose message matches one of messages.
func IgnoreEvent(messages ...string) QueryOption {
	ignored := slices.Clone(messages)
	return WithFilter(func(_ context.Context, event Event) bool {
		return !slices.Contains(ignored, event.Message)
	})
}

// IgnoreSQLContains skips events whose SQL contains any of substrs.
// Empty substrings are ignored. Events with empty SQL are not skipped.
func IgnoreSQLContains(substrs ...string) QueryOption {
	patterns := make([]string, 0, len(substrs))
	for _, s := range substrs {
		if s != "" {
			patterns = append(patterns, s)
		}
	}
	return WithFilter(func(_ context.Context, event Event) bool {
		if event.SQL == "" {
			return true
		}
		for _, substr := range patterns {
			if strings.Contains(event.SQL, substr) {
				return false
			}
		}
		return true
	})
}
