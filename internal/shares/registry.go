package shares

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/akkiei/homecloud-agent/internal/pathguard"
)

// Registry holds the live list of shares. Changes are persisted through the
// supplied function before they become visible, so a failed save leaves the
// previous list in place.
type Registry struct {
	mu      sync.RWMutex
	policy  Policy
	list    []Share
	persist func([]Share) error
	// rejected holds stored shares that break the policy, for example after
	// a hand edit of config.json. They stay in the config so the user can see
	// and remove them, but they are never served.
	rejected map[string]error
}

func NewRegistry(policy Policy, initial []Share, persist func([]Share) error) *Registry {
	r := &Registry{policy: policy, list: slices.Clone(initial), persist: persist, rejected: map[string]error{}}
	for _, s := range r.list {
		_, err := checkFolder(policy, s.Path, r.list, s.ID)
		if isPolicyViolation(err) {
			r.rejected[s.ID] = err
		}
	}
	return r
}

// isPolicyViolation separates unsafe folders from ones that are only missing
// right now, such as a share on an unplugged drive.
func isPolicyViolation(err error) bool {
	for _, target := range []error{ErrInvalidPath, ErrDriveRoot, ErrBlocked, ErrNetworkPath, ErrOverlap} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// List returns the shares that may be served.
func (r *Registry) List() []Share {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.DeleteFunc(slices.Clone(r.list), func(s Share) bool { return r.rejected[s.ID] != nil })
}

// All returns every configured share, including rejected ones.
func (r *Registry) All() []Share {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.list)
}

// Rejected returns stored shares that are not served, with the reason.
func (r *Registry) Rejected() map[string]error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return maps.Clone(r.rejected)
}

func (r *Registry) Get(id string) (Share, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	i := r.indexOf(id)
	if i < 0 || r.rejected[id] != nil {
		return Share{}, false
	}
	return r.list[i], true
}

func (r *Registry) Add(name, path string, readOnly bool) (Share, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	name, err := r.checkName(name, "")
	if err != nil {
		return Share{}, err
	}
	real, err := checkFolder(r.policy, path, r.list, "")
	if err != nil {
		return Share{}, err
	}
	s := Share{ID: uniqueID(name, r.list), Name: name, Path: real, ReadOnly: readOnly}
	if err := r.commit(append(slices.Clone(r.list), s)); err != nil {
		return Share{}, err
	}
	return s, nil
}

// Update changes a share's display name and read-only flag. The ID and path
// stay the same; to change the folder, remove the share and add it again.
func (r *Registry) Update(id, name string, readOnly bool) (Share, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	i := r.indexOf(id)
	if i < 0 {
		return Share{}, ErrNotFound
	}
	name, err := r.checkName(name, id)
	if err != nil {
		return Share{}, err
	}
	next := slices.Clone(r.list)
	next[i].Name = name
	next[i].ReadOnly = readOnly
	if err := r.commit(next); err != nil {
		return Share{}, err
	}
	return next[i], nil
}

// Remove stops sharing a folder. It never deletes files.
func (r *Registry) Remove(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	i := r.indexOf(id)
	if i < 0 {
		return ErrNotFound
	}
	if err := r.commit(slices.Delete(slices.Clone(r.list), i, i+1)); err != nil {
		return err
	}
	delete(r.rejected, id)
	return nil
}

// Resolve maps a client path of the form /<share id>/<path> to its share and
// absolute file-system path. The top level ("/") is not a share; callers list
// shares for it instead.
func (r *Registry) Resolve(userPath string) (Share, string, error) {
	id, rest, _ := strings.Cut(strings.TrimPrefix(userPath, "/"), "/")
	s, ok := r.Get(id)
	if !ok {
		return Share{}, "", ErrNotFound
	}
	abs, err := pathguard.Resolve(s.Path, rest)
	if err != nil {
		return Share{}, "", err
	}
	return s, abs, nil
}

func (r *Registry) indexOf(id string) int {
	return slices.IndexFunc(r.list, func(s Share) bool { return s.ID == id })
}

func (r *Registry) checkName(name, skipID string) (string, error) {
	name, err := normalizeName(name)
	if err != nil {
		return "", err
	}
	for _, s := range r.list {
		if s.ID != skipID && strings.EqualFold(s.Name, name) {
			return "", ErrDuplicateName
		}
	}
	return name, nil
}

func (r *Registry) commit(next []Share) error {
	if err := r.persist(next); err != nil {
		return fmt.Errorf("shares: save: %w", err)
	}
	r.list = next
	return nil
}
