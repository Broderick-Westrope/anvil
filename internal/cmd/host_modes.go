package cmd

import (
	"context"
	"log/slog"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/spf13/cobra"
)

const hostModesTick = 10 * time.Second

type modePermissions interface {
	handoffPermissions
	PermissionYoloLevel() config.YoloLevel
	PermissionSetYoloLevel(config.YoloLevel)
	PermissionBouncerMode() permission.BouncerMode
}

// hostModes are a host's own permission modes, which it returns to once no
// window has been attached for a whole tick, so a mode a window set (its
// --yolo or a toggle) lasts only while windows are attached.
type hostModes struct {
	perms   modePermissions
	clients func() int
	yolo    config.YoloLevel
	// bouncer is "" when no bouncer is set up.
	bouncer permission.BouncerMode
}

// hostModesFor takes perms' modes as the host's own, then applies the modes
// a restart carried for the windows that were attached.
func hostModesFor(cmd *cobra.Command, perms modePermissions, clients func() int) (hostModes, error) {
	m := hostModes{perms: perms, clients: clients, yolo: perms.PermissionYoloLevel(), bouncer: bouncerModeOf(perms)}
	if s, _ := cmd.Flags().GetString("window-yolo"); s != "" {
		// An older host names a level it doesn't know as "YoloLevel(N)", so
		// a level that can't be read stays the host's own rather than
		// stopping the restart that installs a build that knows it.
		if level, err := config.YoloMode(s).Level(); err != nil {
			slog.Warn("Ignoring a window's yolo level this host can't read", "level", s)
		} else {
			perms.PermissionSetYoloLevel(level)
		}
	}
	if err := applyBouncerFlag(cmd, "window-bouncer", perms); err != nil {
		return hostModes{}, err
	}
	return m, nil
}

func bouncerModeOf(perms modePermissions) permission.BouncerMode {
	if !perms.PermissionBouncerConfigured() {
		return ""
	}
	return perms.PermissionBouncerMode()
}

// windowArgs are the serve flags that carry the modes windows set across a
// restart, none while no window is attached.
func (m hostModes) windowArgs() []string {
	if m.clients() == 0 {
		return nil
	}
	var args []string
	if y := m.perms.PermissionYoloLevel(); y != m.yolo {
		args = append(args, "--window-yolo", y.String())
	}
	if b := bouncerModeOf(m.perms); b != m.bouncer {
		args = append(args, "--window-bouncer", string(b))
	}
	return args
}

// watch returns the host to its own modes at each tick that follows a tick
// which also saw no window attached, until ctx ends.
func (m hostModes) watch(ctx context.Context, ticks <-chan time.Time) {
	quiet := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
		if m.clients() > 0 {
			quiet = false
			continue
		}
		if quiet {
			m.perms.PermissionSetYoloLevel(m.yolo)
			if m.bouncer != "" {
				m.perms.PermissionSetBouncerMode(m.bouncer)
			}
		}
		quiet = true
	}
}
