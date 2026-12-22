package main

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"simpleftp/internal/server"
)

func TestWatchBest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b, c := server.Link{URL: "a"}, server.Link{URL: "b"}, server.Link{URL: "c"}
		none := server.Link{}
		// b shows up once (ignored), the network drops, then c stays.
		seen := []server.Link{a, b, a, none, none, c, c, c}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		i := 0
		find := func() (server.Link, bool) {
			l := seen[min(i, len(seen)-1)]
			i++
			return l, l != none
		}
		var got []server.Link
		go watchBest(ctx, time.Second, a, find, func(l server.Link) { got = append(got, l) })
		time.Sleep(20 * time.Second)
		synctest.Wait()
		if len(got) != 1 || got[0] != c {
			t.Errorf("reported %v, want only c", got)
		}
	})
}
