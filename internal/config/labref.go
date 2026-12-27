package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

// LabStateDirs returns the directories of the lab id that exist: its own, and
// "taxiway-<name>" when its ref.json records that name and that directory has no
// ref.json itself. Nothing else proves that it is not what an earlier lab left.
func LabStateDirs(stateDir, id string) ([]string, error) {
	key := LabDirOf(id)
	if key == "" {
		return nil, fmt.Errorf("lab id %q has no name: its directory would be the one of all labs", id)
	}
	ref, _, err := ReadLabRef(stateDir, id)
	if err != nil {
		return nil, err
	}
	names := []string{key}
	if ref.Lab != key && ValidateLabName(ref.Lab) == nil && LabDirOf(ref.Lab) == key {
		if _, err := os.Lstat(filepath.Join(stateDir, ref.Lab, "ref.json")); os.IsNotExist(err) {
			names = append(names, ref.Lab)
		}
	}
	var dirs []string
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(stateDir, name)); err == nil {
			dirs = append(dirs, filepath.Join(stateDir, name))
		}
	}
	return dirs, nil
}

// RemoveLabDirs deletes the given directories and nothing else; of a symbolic
// link, only the link. ref.json and created_at go last: they keep a lab listed,
// and its removal possible again, while anything else could not be deleted.
func RemoveLabDirs(dirs []string) error {
	var errs []error
	for _, dir := range dirs {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			continue
		}
		entries, err := os.ReadDir(dir)
		errs = append(errs, err)
		for _, entry := range entries {
			if name := entry.Name(); name != "ref.json" && name != "created_at" {
				errs = append(errs, os.RemoveAll(filepath.Join(dir, name)))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for _, dir := range dirs {
		errs = append(errs, os.RemoveAll(dir))
	}
	return errors.Join(errs...)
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
