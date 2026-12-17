package remote

// Methods the contract does not carry yet. Each records itself in
// NotCarried and returns zero values, or ErrNotCarried where it can fail.

import (
	"github.com/Broderick-Westrope/anvil/internal/config"
)

func (w *Workspace) PermissionGrantSession(_ string, _ string, _ string, _ config.PermissionAction) error {
	w.missing("PermissionGrantSession")
	return errNotCarried("PermissionGrantSession")
}

func (w *Workspace) PermissionGrantForever(_ string, _ string, _ config.PermissionAction, _ config.Scope) error {
	w.missing("PermissionGrantForever")
	return errNotCarried("PermissionGrantForever")
}
