package consumer

import (
	"context"
	"errors"
	"testing"

	platformevents "github.com/alvor-technologies/iag-platform-go/events"
)

// With ITEMS_FOLLOW_FINANCE off, finance's item events are ignored: nothing
// reaches the store (nil here, so any call would panic).
func TestFinanceItemEventsIgnoredWhenOff(t *testing.T) {
	c := New(Config{}, nil)
	for _, typ := range []string{"finance.stock_item.created", "finance.stock_item.updated", "finance.stock_item.status_changed"} {
		if err := c.dispatch(context.Background(), typ, map[string]any{"id": "x", "code": "A"}); err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
	}
}

func TestFinanceItemEventWithoutIDIsPermanent(t *testing.T) {
	c := New(Config{ItemsFollowFinance: true}, nil)
	err := c.dispatch(context.Background(), "finance.stock_item.created", map[string]any{"code": "A"})
	var perm *platformevents.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("want a permanent error, got %v", err)
	}
}

func TestFinanceTopicOnlyWhenFollowing(t *testing.T) {
	if got := uniqueTopics("iag.operations", ""); len(got) != 1 {
		t.Fatalf("%v", got)
	}
}

// base_unit_changed is ignored when not following finance, and is routed to
// its own handler (an incomplete one is permanent) rather than the plain
// item update when following.
func TestBaseUnitChangedDispatch(t *testing.T) {
	typ := "finance.stock_item.base_unit_changed"
	if err := New(Config{}, nil).dispatch(context.Background(), typ, map[string]any{"id": "x", "code": "A"}); err != nil {
		t.Fatalf("not following: %v", err)
	}
	err := New(Config{ItemsFollowFinance: true}, nil).dispatch(context.Background(), typ, map[string]any{"id": "x", "code": "A", "uom": "bag"})
	var perm *platformevents.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("want a permanent error for an incomplete change, got %v", err)
	}
}
