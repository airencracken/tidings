package reader

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestPublisherQueueProgress(t *testing.T) {
	// One blocked publisher must not stall the fifth check of another publisher.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	feeds := []Feed{}
	for i := range 10 {
		for _, host := range []string{"slow", "fast"} {
			feeds = append(feeds, Feed{ID: int64(i), URL: fmt.Sprintf("https://%s.example/%d", host, i), Title: host})
		}
	}
	release := make(chan struct{})
	fastDone := make(chan struct{})
	complete := make(chan struct{})
	var mu sync.Mutex
	next := map[string]int64{}
	go func() {
		defer close(complete)
		runPublisherQueues(ctx, feeds, func(f Feed) {
			if f.Title == "slow" && f.ID == 0 {
				select {
				case <-release:
				case <-ctx.Done():
					return
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if next[f.Title] != f.ID {
				t.Errorf("concurrent or out of order: %v", f)
			}
			next[f.Title]++
			if f.Title == "fast" && f.ID == 9 {
				close(fastDone)
			}
		})
	}()
	select {
	case <-fastDone:
	case <-time.After(3 * time.Second):
		t.Error("another publisher stalled")
	}
	close(release)
	<-complete
	if next["slow"] != 10 || next["fast"] != 10 {
		t.Fatal(next)
	}
}

func TestPublisherQueueCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	runPublisherQueues(ctx, []Feed{{URL: "https://publisher.example/one"}, {URL: "https://PUBLISHER.example/two"}}, func(Feed) { calls++; cancel() })
	if calls != 1 {
		t.Fatal(calls)
	}
}
