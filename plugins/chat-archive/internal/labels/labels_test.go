package labels

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/internal/protocol"
)

type fakeHost struct{}

func (f *fakeHost) ListAuth(context.Context) ([]protocol.HostAuthFileEntry, error) {
	return []protocol.HostAuthFileEntry{{AuthIndex: "a1", Email: "user@example.invalid", Label: "user@example.invalid", Provider: "claude"}}, nil
}

func (f *fakeHost) GetRuntime(_ context.Context, idx string) (protocol.HostAuthFileEntry, error) {
	if idx == "cfg" {
		return protocol.HostAuthFileEntry{}, errors.New("auth runtime info not found")
	}
	return protocol.HostAuthFileEntry{AuthIndex: idx, ProjectID: "proj-x"}, nil
}

func TestLoopFillsCacheAndLabels(t *testing.T) {
	c := New(map[string]string{"pinned": "Pinned label"})
	h := &fakeHost{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx, h); close(done) }()
	defer func() { cancel(); <-done }()
	wait := func(cond func() bool) {
		deadline := time.Now().Add(3 * time.Second)
		t.Helper()
		for !cond() {
			if !time.Now().Before(deadline) {
				t.Fatal("timed out waiting for label cache")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	wait(func() bool { _, _, ok := c.Lookup("a1"); return ok })
	if e, p, ok := c.Lookup("a1"); !ok || e != "user@example.invalid" || p != "" {
		t.Fatalf("lookup a1 = %q %q %v", e, p, ok)
	}
	c.Want("v1")
	c.Want("cfg")
	wait(func() bool { _, ok := c.Get("cfg"); return ok })
	if entry, ok := c.Get("cfg"); !ok || !entry.Missing || time.Until(entry.retryAt) <= 0 || time.Until(entry.retryAt) > time.Minute {
		t.Fatal("missing bounded negative entry")
	}
	if _, p, ok := c.Lookup("v1"); !ok || p != "proj-x" {
		t.Fatalf("lookup v1 = %q %v", p, ok)
	}
	if l := c.Label("cfg", "k1:"+"abcdef0123456789", "openai", "https://api.example.invalid/v1", "apikey"); l != "openai-apikey@api.example.invalid#abcdef" {
		t.Fatalf("config key label = %q", l)
	}
	if l := c.Label("pinned", "", "claude", "", "oauth"); l != "Pinned label" {
		t.Fatalf("pinned label = %q", l)
	}
	if l := c.Label("a1", "k1:x", "claude", "", "oauth"); l != "user@example.invalid" {
		t.Fatalf("runtime label = %q", l)
	}
}

func TestFullCacheRefreshDoesNotEvictNeighbors(t *testing.T) {
	c := New(nil)
	for i := range 4096 {
		c.put(strconv.Itoa(i), Entry{Label: "old"})
	}
	for i := range 4096 {
		c.put(strconv.Itoa(i), Entry{Label: "updated"})
	}
	for i := range 4096 {
		if v, ok := c.Get(strconv.Itoa(i)); !ok || v.Label != "updated" {
			t.Fatalf("lost a neighbor on refresh: %d", i)
		}
	}
	c.put("new", Entry{Label: "new"})
	if _, ok := c.Get("new"); !ok || len(c.m) != 4096 {
		t.Fatalf("size after insert=%d", len(c.m))
	}
}

type restoredHost struct {
	restored  atomic.Bool
	listFails bool
	gets      atomic.Int32
}

func (h *restoredHost) ListAuth(context.Context) ([]protocol.HostAuthFileEntry, error) {
	if !h.restored.Load() {
		return nil, nil
	}
	if h.listFails {
		return nil, errors.New("temporary list error")
	}
	return []protocol.HostAuthFileEntry{{AuthIndex: "oauth", Email: "restored@example.invalid", Label: "restored"}}, nil
}

func (h *restoredHost) GetRuntime(context.Context, string) (protocol.HostAuthFileEntry, error) {
	h.gets.Add(1)
	if !h.restored.Load() {
		return protocol.HostAuthFileEntry{}, errors.New("temporary lookup error")
	}
	return protocol.HostAuthFileEntry{AuthIndex: "oauth", Email: "restored@example.invalid", Label: "restored"}, nil
}

func TestFailedLookupDoesNotInventAccountType(t *testing.T) {
	for _, failList := range []bool{false, true} {
		t.Run(strconv.FormatBool(failList), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				h := &restoredHost{listFails: failList}
				c := New(map[string]string{"override": "configured"})
				go c.Run(ctx, h)
				synctest.Wait()
				c.Want("oauth")
				synctest.Wait()
				if label := c.Label("oauth", "k1:abcdef", "provider", "https://example.invalid", "oauth"); label != "" {
					t.Errorf("failed OAuth lookup inferred label %q", label)
				}
				if label := c.Label("override", "", "", "", "oauth"); label != "configured" {
					t.Error("lost configured label")
				}
				for range 50 {
					c.Want("oauth")
				}
				synctest.Wait()
				if h.gets.Load() != 1 {
					t.Fatalf("negative-cache hit issued %d calls", h.gets.Load())
				}
				h.restored.Store(true)
				time.Sleep(time.Minute - time.Nanosecond)
				if _, _, ok := c.Lookup("oauth"); !ok {
					t.Fatal("negative lookup expired early")
				}
				time.Sleep(time.Nanosecond)
				if _, _, ok := c.Lookup("oauth"); ok {
					t.Error("negative lookup did not expire after a minute")
				}
				time.Sleep(9 * time.Minute)
				synctest.Wait()
				if failList {
					if _, _, ok := c.Lookup("oauth"); ok {
						t.Error("negative lookup blocked recovery after a failed list")
					}
					c.Want("oauth")
					synctest.Wait()
					if h.gets.Load() != 2 {
						t.Errorf("retried individual lookup %d times", h.gets.Load()-1)
					}
				}
				if email, _, ok := c.Lookup("oauth"); !ok || email != "restored@example.invalid" || c.Label("oauth", "", "", "", "oauth") != "restored" {
					t.Error("restored account not recovered")
				}
			})
		})
	}
}
