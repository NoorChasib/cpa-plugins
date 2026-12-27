package settings

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/client"
)

func TestSettingsJSONRequiresOneCompleteDocument(t *testing.T) {
	const renewal = `{"kind":"renewals","items":[{"id":"0123456789abcdef","baseRevision":"","date":null}]}`
	const add = `{"kind":"organizations","baseRevision":"","ops":[{"op":"add","label":"A","organizationId":"` + orgOne + `"}]}`
	for _, suffix := range []string{" \n\t", "}", "]", " {}"} {
		good := strings.TrimSpace(suffix) == ""
		if _, err := ParseBatch([]byte(renewal + suffix)); (err == nil) != good {
			t.Errorf("batch with %q: %v", suffix, err)
		}
		if _, err := ParseOrganizationsBatch([]byte(add + suffix)); (err == nil) != good {
			t.Errorf("organizations batch with %q: %v", suffix, err)
		}
		path := snapshotIn(t.TempDir())
		raw := append(marshal(t, validFile()), suffix...)
		place(t, FilePath(path), raw)
		s := Open(path)
		if s.Current().Unreadable == good {
			t.Errorf("settings file with %q accepted=%v", suffix, !s.Current().Unreadable)
		}
		if !good {
			if _, err := s.Apply(renewalSave(renewalA, "5", "2026-11-01"), nil, orgNow); !errors.Is(err, ErrUnavailable) || !bytes.Equal(readFile(t, s.Path()), raw) {
				t.Errorf("settings file with %q: %v", suffix, err)
			}
		}
		orgRaw := append(marshal(t, validOrganizations()), suffix...)
		writeOrganizations(t, path, orgRaw)
		o := OpenOrganizations(path)
		if (o.Current().State == client.OrganizationsStateOK) != good {
			t.Errorf("organizations file with %q: %v", suffix, o.Current().State)
		}
		if !good {
			if _, err := o.Apply(OrganizationsBatch{BaseRevision: "4", Ops: []OrganizationOp{removeOp(orgOne)}}, orgNow); !errors.Is(err, ErrOrganizationsUnavailable) || !bytes.Equal(readFile(t, o.Path()), orgRaw) {
				t.Errorf("organizations file with %q: %v", suffix, err)
			}
		}
	}
}

func TestAmbiguousRequestFieldsAreRejected(t *testing.T) {
	for _, body := range []string{
		`{"kind":"renewals","items":[{"id":"0123456789abcdef","baseRevision":"","date":"2026-11-01","date":null}]}`,
		`{"kind":"renewals","items":[],"items":[{"id":"0123456789abcdef","baseRevision":"","date":null}]}`,
		`{"kind":"apiCredits","items":[{"id":"org-3f2a9c1d0b7e","baseRevision":"","monthlyUsd":"2","monthlyUsd":null,"renews":null,"reading":null}]}`,
		`{"kind":"apiCredits","items":[{"id":"org-3f2a9c1d0b7e","baseRevision":"","monthlyUsd":null,"renews":null,"reading":{"remainingUsd":"1","at":"2026-10-09T13:20:00Z"},"reading":null}]}`,
		`{"kind":"apiCredits","items":[{"id":"org-3f2a9c1d0b7e","baseRevision":"","monthlyUsd":null,"renews":null,"reading":{"remainingUsd":"1","remainingUsd":"2","at":"2026-10-09T13:20:00Z"}}]}`,
	} {
		if _, err := ParseBatch([]byte(body)); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("ambiguous request accepted: %s", body)
		}
	}
	if _, err := ParseOrganizationsBatch([]byte(`{"kind":"organizations","baseRevision":"","ops":[],"ops":[{"op":"remove","id":"org-3f2a9c1d0b7e"}]}`)); !errors.Is(err, ErrInvalidRequest) {
		t.Error("duplicate operations accepted")
	}
}

func TestRawOrganizationLabelsRequireUTF8(t *testing.T) {
	path := snapshotIn(t.TempDir())
	raw := bytes.Replace(marshal(t, validOrganizations()), []byte("team"), []byte{'a', 0xff}, 1)
	writeOrganizations(t, path, raw)
	s := OpenOrganizations(path)
	if _, err := s.Apply(OrganizationsBatch{BaseRevision: "4", Ops: []OrganizationOp{removeOp(orgOne)}}, orgNow); !errors.Is(err, ErrOrganizationsUnavailable) || s.Current().State != client.OrganizationsStateUnreadable || !bytes.Equal(readFile(t, s.Path()), raw) {
		t.Error("invalid label normalized or overwritten")
	}
	writeOrganizations(t, path, bytes.Replace(raw, []byte{0xff}, []byte("�"), 1))
	if got := OpenOrganizations(path).Current(); got.State != client.OrganizationsStateOK || got.Items[1].Label != "a�" {
		t.Fatal("valid replacement character refused")
	}
	for _, op := range []string{`{"op":"add","label":"X","organizationId":"` + orgOne + `"}`, `{"op":"rename","label":"X","id":"org-3f2a9c1d0b7e"}`} {
		body := `{"kind":"organizations","baseRevision":"","ops":[` + op + `]}`
		if _, err := ParseOrganizationsBatch([]byte(strings.Replace(body, "X", "\xff", 1))); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("normalized invalid request %s", op)
		}
		if _, err := ParseOrganizationsBatch([]byte(strings.Replace(body, "X", "�", 1))); err != nil {
			t.Error(err)
		}
	}
}
