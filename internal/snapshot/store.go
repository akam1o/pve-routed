package snapshot

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Record is the IP that pve-routed last confirmed as applied for a VM NIC.
type Record struct {
	VMID      int        `json:"vmid"`
	NIC       int        `json:"nic"`
	Node      string     `json:"node"`
	MAC       string     `json:"mac"`
	Bridge    string     `json:"bridge"`
	IP        netip.Addr `json:"ip"`
	Digest    string     `json:"digest"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// Store persists per-VM/NIC snapshots in a directory that can be on shared
// storage. An empty Dir disables the store.
type Store struct {
	Dir string
}

func (s *Store) Enabled() bool {
	return s != nil && s.Dir != ""
}

func (s *Store) path(vmid, nic int) string {
	return filepath.Join(s.Dir, fmt.Sprintf("%d-%d.json", vmid, nic))
}

func (s *Store) Load(vmid, nic int) (Record, bool, error) {
	if !s.Enabled() {
		return Record{}, false, nil
	}
	b, err := os.ReadFile(s.path(vmid, nic))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Record{}, false, nil
		}
		return Record{}, false, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, false, fmt.Errorf("decode snapshot %d/%d: %w", vmid, nic, err)
	}
	return r, true, nil
}

func (s *Store) Save(r Record) error {
	if !s.Enabled() {
		return nil
	}
	if err := os.MkdirAll(s.Dir, 0o750); err != nil {
		return err
	}
	b, err := json.MarshalIndent(&r, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(s.Dir, ".snapshot-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(name)
	}
	if err := tmp.Chmod(0o640); err != nil {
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
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, s.path(r.VMID, r.NIC)); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func (s *Store) Delete(vmid, nic int) error {
	if !s.Enabled() {
		return nil
	}
	err := os.Remove(s.path(vmid, nic))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *Store) List() ([]Record, error) {
	if !s.Enabled() {
		return nil, nil
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []Record
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.Dir, e.Name()))
		if err != nil {
			return nil, err
		}
		var r Record
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("decode snapshot %s: %w", e.Name(), err)
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].VMID != out[j].VMID {
			return out[i].VMID < out[j].VMID
		}
		return out[i].NIC < out[j].NIC
	})
	return out, nil
}
