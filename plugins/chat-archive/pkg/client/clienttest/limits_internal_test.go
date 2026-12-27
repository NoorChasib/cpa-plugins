package clienttest

import (
	"bytes"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/chat-archive/pkg/wire"
)

func TestRequestUsesLimitsAtAdmission(t *testing.T) {
	s := NewServer(Options{})
	defer s.Close()
	_, token := s.AddSource("importer", "test")
	data := []byte("synthetic piece")
	hash := wire.Hash(sha256.Sum256(data))
	put := func(body io.Reader) int {
		req := httptest.NewRequest(http.MethodPut, wire.PathPiecePrefix+hash.String(), body)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(wire.HeaderPieceKind, "text")
		rec := httptest.NewRecorder()
		s.serve(rec, req)
		return rec.Code
	}
	rd, wr := io.Pipe()
	defer rd.Close()
	defer wr.Close()
	result := make(chan int, 1)
	go func() { defer rd.Close(); result <- put(rd) }()
	// The first read has started. Change the per-kind limit before the
	// rest of the body arrives, without blocking the reader on the mutex.
	if _, err := wr.Write(data[:1]); err != nil {
		t.Fatal(err)
	}
	lower := wire.DefaultLimits
	lower.TextPiece = 1
	s.SetLimits(lower)
	if _, err := wr.Write(data[1:]); err != nil {
		t.Fatal(err)
	}
	wr.Close()
	if got := <-result; got != http.StatusCreated {
		t.Errorf("limit changed mid-request: %d", got)
	}
	if got := put(bytes.NewReader(data)); got != http.StatusRequestEntityTooLarge {
		t.Errorf("new limit not applied: %d", got)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 1000 {
			s.SetLimits(wire.DefaultLimits)
			s.SetLimits(lower)
		}
	})
	for range 32 {
		if got := put(bytes.NewReader(data)); got != http.StatusOK && got != http.StatusCreated && got != http.StatusRequestEntityTooLarge {
			t.Errorf("concurrent PUT: %d", got)
		}
	}
	wg.Wait()
}
