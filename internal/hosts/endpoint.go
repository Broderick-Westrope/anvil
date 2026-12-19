package hosts

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Broderick-Westrope/anvil/internal/api"
)

func endpointPath(runDir, key string) string {
	return filepath.Join(runDir, key+".json")
}

// WriteEndpoint replaces the endpoint file for ep.Key in one rename, so a
// reader never sees it half written.
func WriteEndpoint(runDir string, ep api.Endpoint) error {
	raw, err := json.Marshal(ep)
	if err != nil {
		return fmt.Errorf("encode endpoint: %w", err)
	}
	// The chief host's lock lives outside runDir, so a chief host started
	// directly on a fresh data dir may be the first to need it.
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return fmt.Errorf("write endpoint: %w", err)
	}
	tmp, err := os.CreateTemp(runDir, ep.Key+".*.tmp")
	if err != nil {
		return fmt.Errorf("write endpoint: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write endpoint: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write endpoint: %w", err)
	}
	if err := os.Rename(tmp.Name(), endpointPath(runDir, ep.Key)); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write endpoint: %w", err)
	}
	return nil
}

func ReadEndpoint(runDir, key string) (api.Endpoint, error) {
	raw, err := os.ReadFile(endpointPath(runDir, key))
	if err != nil {
		return api.Endpoint{}, fmt.Errorf("read endpoint %s: %w", key, err)
	}
	var ep api.Endpoint
	if err := json.Unmarshal(raw, &ep); err != nil {
		return api.Endpoint{}, fmt.Errorf("decode endpoint %s: %w", key, err)
	}
	return ep, nil
}

func RemoveEndpoint(runDir, key string) {
	_ = os.Remove(endpointPath(runDir, key))
}

// List returns the endpoints of the hosts running now, ordered by working
// directory then key. Files of hosts that no longer hold their lock, and
// pid-named window files, are skipped. A missing run dir lists none.
func List(runDir string) ([]api.Endpoint, error) {
	entries, err := os.ReadDir(runDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list hosts in %s: %w", runDir, err)
	}
	var out []api.Endpoint
	for _, e := range entries {
		key, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		ep, err := ReadEndpoint(runDir, key)
		if err != nil || ep.Key != key || !Running(runDir, key) {
			continue
		}
		out = append(out, ep)
	}
	slices.SortFunc(out, func(a, b api.Endpoint) int {
		return cmp.Or(strings.Compare(a.WorkingDir, b.WorkingDir), strings.Compare(a.Key, b.Key))
	})
	return out, nil
}
