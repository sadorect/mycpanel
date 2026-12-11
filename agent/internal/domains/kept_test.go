package domains

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestKeptAccountLifecycle(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	if _, err := m.Create(CreateSpec{Domain: "one.com", User: "keepme"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(CreateSpec{Domain: "two.com", User: "keepme"}); err != nil {
		t.Fatal(err)
	}
	// not the last site: nothing kept yet
	if _, err := m.Delete(DeleteSpec{Domain: "one.com"}); err != nil {
		t.Fatal(err)
	}
	if k, _ := m.KeptAccounts(); len(k) != 0 {
		t.Fatalf("kept too early: %+v", k)
	}
	// the last site without the account: remembered
	res, err := m.Delete(DeleteSpec{Domain: "two.com"})
	if err != nil || !strings.Contains(strings.Join(res.Notes, " "), "kept and can be deleted later") {
		t.Fatalf("delete: %+v %v", res, err)
	}
	k, err := m.KeptAccounts()
	if err != nil || len(k) != 1 || k[0].User != "keepme" {
		t.Fatalf("kept: %+v %v", k, err)
	}

	// a new site may reuse it; then it is no longer kept
	res, err = m.Create(CreateSpec{Domain: "three.com", User: "keepme"})
	if err != nil || !strings.Contains(strings.Join(res.Notes, " "), "kept since") {
		t.Fatalf("reuse: %+v %v", res, err)
	}
	if k, _ := m.KeptAccounts(); len(k) != 0 {
		t.Fatalf("still listed while it has a site: %+v", k)
	}
	if _, err := m.DeleteAccount(DeleteAccountSpec{User: "keepme"}); KindOf(err) != KindNotFound {
		t.Fatalf("an account with a site was deletable: %v", err)
	}
	if _, err := m.Delete(DeleteSpec{Domain: "three.com"}); err != nil {
		t.Fatal(err)
	}

	// something else (a database) still uses it: refused
	m.UserInUse = func(string) ([]string, error) { return []string{"database keepme_db"}, nil }
	if _, err := m.DeleteAccount(DeleteAccountSpec{User: "keepme"}); KindOf(err) != KindConflict {
		t.Fatalf("in use: %v", err)
	}
	m.UserInUse = nil

	removed := ""
	m.BeforeUserRemove = func(u string) error { removed = u; return nil }
	res, err = m.DeleteAccount(DeleteAccountSpec{User: "keepme", DryRun: true})
	if err != nil || !strings.Contains(res.Steps[0], "irreversible") {
		t.Fatalf("plan: %+v %v", res, err)
	}
	if ok, _ := m.Users.Exists("keepme"); !ok || removed != "" {
		t.Fatal("dry run deleted the account")
	}
	if res, err = m.DeleteAccount(DeleteAccountSpec{User: "keepme"}); err != nil || res.Status != "deleted" {
		t.Fatalf("delete account: %+v %v", res, err)
	}
	if ok, _ := m.Users.Exists("keepme"); ok || removed != "keepme" {
		t.Fatal("account not deleted, or the cleanup hook did not run")
	}
	if k, _ := m.KeptAccounts(); len(k) != 0 {
		t.Fatalf("listed after deletion: %+v", k)
	}
}

func TestDeleteAccountOnlyForKeptAccounts(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	// a user mycpanel never managed
	if err := m.Users.Create("stranger", filepath.Join(m.HomeBase, "stranger")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.DeleteAccount(DeleteAccountSpec{User: "stranger"}); KindOf(err) != KindNotFound {
		t.Fatalf("deleted an account it did not keep: %v", err)
	}
	if ok, _ := m.Users.Exists("stranger"); !ok {
		t.Fatal("stranger was removed")
	}
	if _, err := m.DeleteAccount(DeleteAccountSpec{User: "../etc"}); KindOf(err) != KindInvalid {
		t.Fatalf("bad name: %v", err)
	}
}

func TestRemoveUserKeepsNoRecord(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	if _, err := m.Create(CreateSpec{Domain: "gone.com", User: "goner"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Delete(DeleteSpec{Domain: "gone.com", RemoveUser: true}); err != nil {
		t.Fatal(err)
	}
	if k, _ := m.KeptAccounts(); len(k) != 0 {
		t.Fatalf("a removed account is listed: %+v", k)
	}
}
