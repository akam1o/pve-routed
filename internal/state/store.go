package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/akam1o/pve-routed/internal/ownership"
)

const snapshotVersion = 1

type snapshot struct {
	Version int                `json:"version"`
	Records []ownership.Record `json:"records"`
}

// Load reads local ownership records. A missing file is an empty state.
func Load(path string) (map[ownership.RecordKey]ownership.Record, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[ownership.RecordKey]ownership.Record{}, nil
		}
		return nil, err
	}
	var s snapshot
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("decode state %q: %w", path, err)
	}
	if s.Version != snapshotVersion {
		return nil, fmt.Errorf("unsupported state version %d in %q", s.Version, path)
	}
	out := make(map[ownership.RecordKey]ownership.Record, len(s.Records))
	for _, r := range s.Records {
		out[ownership.RecordKey{VMID: r.VMID, NIC: r.NIC}] = r
	}
	return out, nil
}

// Save atomically writes local ownership records.
func Save(path string, records map[ownership.RecordKey]ownership.Record) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	s := snapshot{Version: snapshotVersion, Records: make([]ownership.Record, 0, len(records))}
	for _, r := range records {
		s.Records = append(s.Records, r)
	}
	// Deterministic order is not required for correctness, but makes tests and
	// diffs stable.
	sortRecords(s.Records)
	b, err := json.MarshalIndent(&s, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(dir, ".pve-routed-state-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func sortRecords(rs []ownership.Record) {
	sort.Slice(rs, func(i, j int) bool {
		if rs[i].VMID != rs[j].VMID {
			return rs[i].VMID < rs[j].VMID
		}
		return rs[i].NIC < rs[j].NIC
	})
}
