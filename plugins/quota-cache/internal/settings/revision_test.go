package settings

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"testing"
	"time"
)

func TestRestoringOrganizationsWhileClosedRejectsStaleDraft(t *testing.T) {
	path := snapshotIn(t.TempDir())
	s := OpenOrganizations(path)
	add, err := s.Apply(OrganizationsBatch{Ops: []OrganizationOp{addOp("original", orgOne)}}, orgNow)
	if err != nil {
		t.Fatal(err)
	}
	backup := readFile(t, s.Path())
	draft, err := s.Apply(OrganizationsBatch{BaseRevision: RevisionText(add.Revision), Ops: []OrganizationOp{renameOp(orgOne, "draft")}}, orgNow)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	place(t, s.Path(), backup)
	s = OpenOrganizations(path)
	later := orgNow.Add(24 * time.Hour)
	fresh, err := s.Apply(OrganizationsBatch{BaseRevision: RevisionText(add.Revision), Ops: []OrganizationOp{renameOp(orgOne, "current")}}, later)
	if err != nil {
		t.Fatal(err)
	}
	var conflict *OrganizationsConflictError
	_, err = s.Apply(OrganizationsBatch{BaseRevision: RevisionText(draft.Revision), Ops: []OrganizationOp{removeOp(orgOne)}}, later)
	if !errors.As(err, &conflict) || fresh.Revision <= draft.Revision || conflict.Revision != RevisionText(fresh.Revision) || s.Current().Items[0].Label != "current" {
		t.Fatalf("stale draft at %d, new revision %d: %v", draft.Revision, fresh.Revision, err)
	}
}

func TestOrganizationsRevisionExhaustion(t *testing.T) {
	path := snapshotIn(t.TempDir())
	doc := validOrganizations()
	doc["revision"] = RevisionText(math.MaxUint64)
	doc["organizations"] = doc["organizations"].([]any)[:1]
	before := writeOrganizations(t, path, doc)
	s := OpenOrganizations(path)
	apply := func(op OrganizationOp) error {
		_, err := s.Apply(OrganizationsBatch{BaseRevision: RevisionText(math.MaxUint64), Ops: []OrganizationOp{op}}, orgNow)
		return err
	}
	if err := apply(renameOp(orgOne, "personal-1")); err != nil {
		t.Fatal("no-op rejected", err)
	}
	var op *OpError
	if err := apply(removeOp(orgTwo)); !errors.As(err, &op) {
		t.Fatal("validation skipped", err)
	}
	if err := apply(removeOp(orgOne)); !errors.Is(err, ErrFull) || !bytes.Equal(readFile(t, s.Path()), before) {
		t.Fatal("exhausted revision allowed file change", err)
	}
	if err := os.Remove(s.Path()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(OrganizationsBatch{Ops: []OrganizationOp{addOp("again", orgOne)}}, orgNow); !errors.Is(err, ErrFull) || exists(s.Path()) {
		t.Fatal("lost high watermark after deletion", err)
	}
}

// Reopening resets the in-memory throttle. Even repeated bursts must not
// issue a revision that a fresh store can issue a minute after a restore.
func TestRevisionLeadAcrossRestarts(t *testing.T) {
	for _, orgs := range []bool{false, true} {
		t.Run(fmt.Sprintf("organizations=%t", orgs), func(t *testing.T) {
			path := snapshotIn(t.TempDir())
			var filename string
			var change func(int, time.Time) (uint64, error)
			var closeStore func()
			reopen := func() {
				if closeStore != nil {
					closeStore()
				}
				if orgs {
					s := OpenOrganizations(path)
					filename, closeStore = s.Path(), s.Close
					change = func(i int, at time.Time) (uint64, error) {
						op := renameOp(orgOne, fmt.Sprint("label", i))
						if i == 0 {
							op = addOp("original", orgOne)
						}
						res, err := s.Apply(OrganizationsBatch{BaseRevision: RevisionText(s.Current().Revision), Ops: []OrganizationOp{op}}, at)
						return res.Revision, err
					}
				} else {
					s := Open(path)
					filename, closeStore = s.Path(), s.Close
					change = func(i int, at time.Time) (uint64, error) {
						res, err := s.Apply(renewalSave(renewalA, RevisionText(s.Current().Renewals[renewalA].Rev), fmt.Sprintf("2026-11-%02d", i%28+1)), nil, at)
						return res.Revision, err
					}
				}
			}
			var backup []byte
			var highest uint64
			for burst := range 3 {
				reopen()
				when := orgNow.Add(time.Duration(burst) * 10 * time.Second)
				for i := range 30 {
					rev, err := change(30*burst+i, when)
					if burst == 2 && i == 20 && errors.Is(err, ErrTooManyWrites) {
						break
					}
					if err != nil || rev <= highest {
						t.Fatalf("burst %d save %d: %v revision %d after %d", burst, i, err, rev, highest)
					}
					highest = rev
					if backup == nil {
						backup = readFile(t, filename)
					}
				}
			}
			if highest != orgFirst+79 {
				t.Fatalf("expected last safe revision at +79s, got %d", highest)
			}
			closeStore()
			closeStore = nil
			place(t, filename, backup)
			reopen()
			fresh, err := change(100, orgNow.Add(81*time.Second))
			if err != nil || fresh <= highest {
				t.Fatalf("reissued revision %d after %d: %v", fresh, highest, err)
			}
		})
	}
}
