package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// Workspace holds the optional workspace configuration for a lab.
// It is stored in ref.json under the "workspace" key.
type Workspace struct {
	Repo string `json:"repo"`
	Ref  string `json:"ref,omitempty"`
	Path string `json:"path,omitempty"`
	Fork string `json:"fork,omitempty"` // URL of the isolated per-lab Git remote
}

// LabRefFile is the JSON structure written to <stateDir>/<lab>/ref.json.
// It is the canonical source of truth for reconstructing a LabRef from a lab name.
type LabRefFile struct {
	Version             int                  `json:"version"`
	Lab                 string               `json:"lab"`
	Orch                string               `json:"orch"`
	Driver              string               `json:"driver,omitempty"`
	Workspace           *Workspace           `json:"workspace,omitempty"`
	OrchestratorProfile *OrchestratorProfile `json:"orchestrator_profile,omitempty"`
	Settings            map[string]string    `json:"settings,omitempty"`
}

func labRefPath(stateDir, id string) string {
	return filepath.Join(stateDir, LabDirOf(id), "ref.json")
}

// WriteLabRef writes ref.json for id into stateDir using an atomic tmp+rename.
// Creates parent directories as needed. Always writes version 5.
// id may be the full driver id ("taxiway-<lab>") or just the lab name ("<lab>").
func WriteLabRef(stateDir, id string, ref LabRef) error {
	if ref.Driver == "" {
		return fmt.Errorf("labref: driver is required for %s", id)
	}
	dir := filepath.Join(stateDir, LabDirOf(id))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("labref: mkdir %s: %w", dir, err)
	}
	f := LabRefFile{
		Version:             5,
		Lab:                 ref.Lab,
		Orch:                ref.Orch,
		Driver:              ref.Driver,
		Workspace:           ref.Workspace,
		OrchestratorProfile: ref.OrchestratorProfile,
		Settings:            ref.Settings,
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("labref: marshal: %w", err)
	}
	data = append(data, '\n')
	// Atomic write: write to tmp then rename.
	tmp := labRefPath(stateDir, id) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("labref: write tmp: %w", err)
	}
	if err := os.Rename(tmp, labRefPath(stateDir, id)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("labref: rename: %w", err)
	}
	return nil
}

// fullNameEntries is what Taxiway keeps under a lab's full name; everything else
// is under the short one.
var fullNameEntries = []string{"git", "recordings", "source", "record-player.port"}

// LabDir is a directory to delete, as it was when it was listed. The deletion
// works from it alone, and keeps what appeared or was replaced since.
type LabDir struct {
	Path string
	// Own: the lab's own directory, which goes whole. In the one of its full name,
	// only the entries listed here go.
	Own     bool
	entries []string
	info    os.FileInfo
}

// ListLabDir lists the directory name of stateDir for deletion. Under a lab's
// full name, it lists what Taxiway keeps there, or everything with all.
func ListLabDir(stateDir, name string, all bool) (LabDir, error) {
	dir := LabDir{Path: filepath.Join(stateDir, name), Own: LabDirOf(name) == name}
	info, err := os.Lstat(dir.Path)
	if err != nil {
		return dir, err
	}
	dir.info = info
	if dir.Own {
		return dir, nil
	}
	entries, err := os.ReadDir(dir.Path)
	if err != nil {
		return dir, err
	}
	for _, entry := range entries {
		if all || slices.Contains(fullNameEntries, entry.Name()) {
			dir.entries = append(dir.entries, entry.Name())
		}
	}
	return dir, nil
}

// Present reports whether the directory is still there. It is an error when
// another one took its place.
func (dir LabDir) Present() (bool, error) {
	info, err := os.Lstat(dir.Path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !os.SameFile(info, dir.info) {
		return false, fmt.Errorf("%s was replaced after it was listed, so it is kept: run the command again", dir.Path)
	}
	return true, nil
}

// Lists reports whether the entry name of the directory is to be deleted. What a
// symbolic link leads to is not Taxiway's to delete.
func (dir LabDir) Lists(name string) bool {
	if dir.Own {
		return dir.info.IsDir()
	}
	return slices.Contains(dir.entries, name)
}

// LabStateDirs lists what stateDir holds for the lab id: its own directory, or
// the symbolic link in its place, and the directory of its full name,
// "taxiway-<name>".
func LabStateDirs(stateDir, id string) ([]LabDir, error) {
	key := LabDirOf(id)
	if key == "" {
		return nil, fmt.Errorf("lab id %q has no name: its directory would be the one of all labs", id)
	}
	ref, ok, err := ReadLabRef(stateDir, id)
	if err != nil {
		return nil, err
	}
	var names []string
	if _, err := os.Lstat(filepath.Join(stateDir, key)); err == nil {
		names = append(names, key)
	}
	recorded := ""
	if ok && ref.Lab != key && ValidateLabName(ref.Lab) == nil && LabDirOf(ref.Lab) == key {
		recorded = ref.Lab
		if isRealDirWithoutRef(filepath.Join(stateDir, recorded)) {
			names = append(names, recorded)
		}
	}
	// A lab created by its full name may have been used by the short one since.
	if name := DefaultPrefix + key; name != recorded && IsFullNameDir(stateDir, name) {
		names = append(names, name)
	}
	var dirs []LabDir
	for _, name := range names {
		dir, err := ListLabDir(stateDir, name, false)
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, dir)
	}
	return dirs, nil
}

// IsFullNameDir reports whether the directory name of stateDir holds only what
// Taxiway keeps under a lab's full name.
func IsFullNameDir(stateDir, name string) bool {
	dir := filepath.Join(stateDir, name)
	if LabDirOf(name) == name || !isRealDirWithoutRef(dir) {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !slices.Contains(fullNameEntries, entry.Name()) {
			return false
		}
	}
	return true
}

// isRealDirWithoutRef: with a ref.json of its own, it is another lab's directory.
func isRealDirWithoutRef(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	_, err = os.Lstat(filepath.Join(dir, "ref.json"))
	return os.IsNotExist(err)
}

// RemoveLabDirs deletes the listed directories and nothing else. The labs' own
// go last, and in them ref.json and created_at: they keep a lab listed, and its
// removal possible again, while anything else could not be deleted.
func RemoveLabDirs(dirs []LabDir) error {
	var errs []error
	for _, dir := range dirs {
		if !dir.Own {
			errs = append(errs, dir.removeEntries())
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for _, dir := range dirs {
		if dir.Own {
			errs = append(errs, dir.removeOwn())
		}
	}
	return errors.Join(errs...)
}

func (dir LabDir) removeEntries() error {
	if present, err := dir.Present(); !present {
		return err
	}
	var errs []error
	for _, name := range dir.entries {
		errs = append(errs, os.RemoveAll(filepath.Join(dir.Path, name)))
	}
	// It stays while it holds something that was not listed.
	if err := os.Remove(dir.Path); err != nil && !errors.Is(err, os.ErrExist) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (dir LabDir) removeOwn() error {
	if present, err := dir.Present(); !present {
		return err
	}
	if !dir.info.IsDir() {
		return os.Remove(dir.Path)
	}
	entries, err := os.ReadDir(dir.Path)
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		if name := entry.Name(); name != "ref.json" && name != "created_at" {
			errs = append(errs, os.RemoveAll(filepath.Join(dir.Path, name)))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return os.RemoveAll(dir.Path)
}

// ReadLabRef reads ref.json for id from stateDir.
// Returns (ref, true, nil) when found, (LabRef{}, false, nil) when absent,
// and (LabRef{}, false, err) when the file exists but cannot be parsed.
//
// Missing optional fields are decoded as zero values.
func ReadLabRef(stateDir, id string) (LabRef, bool, error) {
	data, err := os.ReadFile(labRefPath(stateDir, id))
	if errors.Is(err, os.ErrNotExist) {
		return LabRef{}, false, nil
	}
	if err != nil {
		return LabRef{}, false, fmt.Errorf("labref: read %s: %w", id, err)
	}
	var f LabRefFile
	if err := json.Unmarshal(data, &f); err != nil {
		return LabRef{}, false, fmt.Errorf("labref: parse %s: %w", id, err)
	}
	return LabRef{
		Lab:                 f.Lab,
		Orch:                f.Orch,
		Driver:              f.Driver,
		Workspace:           f.Workspace,
		OrchestratorProfile: f.OrchestratorProfile,
		Settings:            f.Settings,
	}, true, nil
}
