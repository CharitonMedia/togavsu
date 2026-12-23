package inference

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestCatalogCoalescesAndKeepsMostRecentConnectionRevision(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var catalog Catalog
		var reads atomic.Int32
		fetch := func() ([]string, bool, error) {
			reads.Add(1)
			return []string{"older"}, true, nil
		}
		release := make(chan struct{})
		results := make(chan error, 2)
		go func() {
			_, err := catalog.Refresh(t.Context(), "one", 1, time.Now, func() ([]string, bool, error) {
				<-release
				return fetch()
			})
			results <- err
		}()
		synctest.Wait()
		go func() {
			result, err := catalog.Refresh(t.Context(), "one", 1, time.Now, fetch)
			if err == nil && (len(result) != 1 || result[0] != "older") {
				t.Errorf("joined refresh returned %v", result)
			}
			results <- err
		}()
		synctest.Wait()
		if _, err := catalog.Refresh(t.Context(), "one", 2, time.Now, func() ([]string, bool, error) {
			return []string{"current"}, true, nil
		}); err != nil {
			t.Fatal(err)
		}
		close(release)
		for range 2 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		if reads.Load() != 1 {
			t.Fatalf("duplicate refresh made %d provider calls", reads.Load())
		}
		if _, err := catalog.Refresh(context.Background(), "one", 2, time.Now, func() ([]string, bool, error) {
			return nil, false, ErrProvider
		}); err != ErrProvider {
			t.Fatalf("transient refresh failure not returned: %v", err)
		}
		check, ok := catalog.LastCheck("one", 2)
		if !ok || check.Ready || catalog.Availability(Key{ConnectionID: "one", ConnectionRevision: 2, Model: "current"}) != ModelAvailable ||
			catalog.Availability(Key{ConnectionID: "one", ConnectionRevision: 1, Model: "older"}) != ModelUnknown {
			t.Fatalf("an old refresh or transient failure replaced confirmed current inventory: %+v", check)
		}
		if _, err := catalog.Refresh(t.Context(), "one", 2, time.Now, func() ([]string, bool, error) {
			return []string{"current"}, false, nil
		}); err != nil {
			t.Fatal(err)
		}
		if got := catalog.Availability(Key{ConnectionID: "one", ConnectionRevision: 2, Model: "later-page"}); got != ModelUnavailable {
			t.Fatalf("partial response discarded the last complete inventory: %s", got)
		}
	})
}
