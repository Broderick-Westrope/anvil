package hosts

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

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

// ReadEndpoint reads the endpoint file for key.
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

// RemoveEndpoint deletes the endpoint file for key.
func RemoveEndpoint(runDir, key string) {
	_ = os.Remove(endpointPath(runDir, key))
}
