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
