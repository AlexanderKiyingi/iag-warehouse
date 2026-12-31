package store

import (
	"sync"
	"testing"

	"github.com/google/uuid"
)

// A site saved without a code gets the next for its kind; a typed one is kept.
func TestFacilityCodesAreGivenWhenBlank(t *testing.T) {
	s, ctx := testPool(t)
	mk := func(code, siteType string) string {
		t.Helper()
		f, err := s.CreateFacility(ctx, CreateFacilityInput{Code: code, Name: "Site", SiteType: siteType})
		if err != nil {
			t.Fatalf("site %q: %v", code, err)
		}
		return f.Code
	}
	for siteType, prefix := range map[string]string{"fg_warehouse": "WH-", "fleet_store": "ST-", "mill": "LOC-"} {
		if got := mk("", siteType); len(got) != len(prefix)+4 || got[:len(prefix)] != prefix {
			t.Errorf("%s got %q, want %s0001 style", siteType, got, prefix)
		}
	}
	typed := "NTG-" + uuid.NewString()[:6]
	if got := mk(typed, "mill"); got != typed {
		t.Errorf("typed code became %q", got)
	}

	const n = 10
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[string]bool{}
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, err := s.CreateFacility(ctx, CreateFacilityInput{Name: "Same moment", SiteType: "yard"})
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			seen[f.Code] = true
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(seen) != n {
		t.Errorf("%d codes for %d sites: %v", len(seen), n, seen)
	}
}
