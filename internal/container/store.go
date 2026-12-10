package container

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// Store persists State as JSON under Root/containers/<id>/state.json.
// Writes go through a temp file + rename so a crash never leaves a torn file.
type Store struct {
	Root string
}

func NewStore(root string) Store { return Store{Root: root} }

func (s Store) Dir(id string) string     { return filepath.Join(s.Root, "containers", id) }
func (s Store) LogPath(id string) string { return filepath.Join(s.Dir(id), "logs", "container.log") }

func (s Store) statePath(id string) string { return filepath.Join(s.Dir(id), "state.json") }

// Prepare creates the container's working directories.
func (s Store) Prepare(id string) error {
	for _, d := range []string{s.Dir(id), filepath.Join(s.Dir(id), "logs"),
		filepath.Join(s.Dir(id), "upper"), filepath.Join(s.Dir(id), "work")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", d, err)
		}
	}
	return nil
}

func (s Store) Save(st State) error {
	if err := s.Prepare(st.ID); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.statePath(st.ID) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.statePath(st.ID))
}

func (s Store) Load(id string) (State, error) {
	var st State
	b, err := os.ReadFile(s.statePath(id))
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, fmt.Errorf("corrupt state for %s: %w", id, err)
	}
	return st, nil
}

func (s Store) List() ([]State, error) {
	dir := filepath.Join(s.Root, "containers")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]State, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		st, err := s.Load(e.Name())
		if err != nil {
			continue // half-created container; ignore
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (s Store) Delete(id string) error {
	return os.RemoveAll(s.Dir(id))
}
