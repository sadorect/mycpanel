package domains

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// A kept account is a system user mycpanel created whose last site was
// deleted without the account (its files were kept). The agent remembers
// it, so it can still be deleted later, or reused by a new site, instead
// of becoming an account nobody manages.
type KeptAccount struct {
	User  string    `json:"user"`
	Home  string    `json:"home"`
	Since time.Time `json:"since"`
}

type DeleteAccountSpec struct {
	User   string `json:"user"`
	DryRun bool   `json:"dry_run"`
}

func (m *Manager) keptDir() string { return filepath.Join(m.StateDir, "kept-accounts") }

func (m *Manager) keptPath(user string) string { return filepath.Join(m.keptDir(), user+".json") }

func (m *Manager) loadKept(user string) (*KeptAccount, error) {
	b, err := os.ReadFile(m.keptPath(user))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var k KeptAccount
	if err := json.Unmarshal(b, &k); err != nil {
		return nil, fmt.Errorf("corrupt kept-account record for %s: %w", user, err)
	}
	return &k, nil
}

func (m *Manager) keepStep(user string) mutate.Step {
	return mutate.Step{
		Desc: fmt.Sprintf("remember system user %s as kept without sites (it can be deleted later)", user),
		Do: func() error {
			if err := os.MkdirAll(m.keptDir(), 0o700); err != nil {
				return err
			}
			b, _ := json.MarshalIndent(KeptAccount{User: user, Home: filepath.Join(m.HomeBase, user), Since: m.now().UTC()}, "", "  ")
			return writeAtomic(m.keptPath(user), b, 0o600)
		},
		Undo: func() error { return removeIfExists(m.keptPath(user)) },
	}
}

// KeptAccounts lists kept accounts that still exist and have no site.
func (m *Manager) KeptAccounts() ([]KeptAccount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entries, err := os.ReadDir(m.keptDir())
	if errors.Is(err, os.ErrNotExist) {
		return []KeptAccount{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []KeptAccount{}
	for _, e := range entries {
		user := strings.TrimSuffix(e.Name(), ".json")
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" || ValidateUser(user) != nil {
			continue
		}
		k, err := m.loadKept(user)
		if err != nil {
			return nil, err
		}
		if ok, err := m.Users.Exists(user); err != nil {
			return nil, err
		} else if !ok {
			continue // removed outside mycpanel
		}
		if site, err := m.otherSiteOf(user, ""); err != nil {
			return nil, err
		} else if site != nil {
			continue
		}
		out = append(out, *k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].User < out[j].User })
	return out, nil
}

// DeleteAccount deletes a kept account and its home directory. Only an
// account the agent recorded as kept, with no site and nothing else (such
// as databases) still using it.
func (m *Manager) DeleteAccount(spec DeleteAccountSpec) (*Result, error) {
	if err := ValidateUser(spec.User); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	k, err := m.loadKept(spec.User)
	if err != nil {
		return nil, err
	}
	if k == nil {
		return nil, notFound("system user " + quote(spec.User) + " is not an account mycpanel kept")
	}
	if site, err := m.otherSiteOf(spec.User, ""); err != nil {
		return nil, err
	} else if site != nil {
		return nil, conflict(fmt.Sprintf("system user %q has the site %s again; delete that instead", spec.User, site.Domain))
	}
	res := &Result{User: spec.User, Status: "planned"}
	if m.UserInUse != nil {
		used, err := m.UserInUse(spec.User)
		if err != nil {
			return nil, err
		}
		if len(used) > 0 {
			return nil, conflict(fmt.Sprintf("system user %q still has %s; remove that first", spec.User, strings.Join(used, ", ")))
		}
	}
	exists, err := m.Users.Exists(spec.User)
	if err != nil {
		return nil, err
	}
	var steps []mutate.Step
	if exists {
		steps = append(steps, mutate.Step{
			Desc: fmt.Sprintf("delete system user %s and its home directory (irreversible)", spec.User),
			Do: func() error {
				if m.BeforeUserRemove != nil {
					if err := m.BeforeUserRemove(spec.User); err != nil {
						return err
					}
				}
				if err := m.Users.Delete(spec.User, true); err != nil {
					return err
				}
				if m.UserRemoved != nil {
					return m.UserRemoved(spec.User)
				}
				return nil
			},
		})
	} else {
		res.Notes = append(res.Notes, fmt.Sprintf("system user %q no longer exists", spec.User))
	}
	steps = append(steps, mutate.Step{
		Desc: "forget the kept account " + spec.User,
		Do:   func() error { return removeIfExists(m.keptPath(spec.User)) },
	})
	res.Steps = mutate.Descriptions(steps)
	if spec.DryRun {
		return res, nil
	}
	if err := mutate.Apply(steps); err != nil {
		return nil, err
	}
	res.Status = "deleted"
	return res, nil
}
