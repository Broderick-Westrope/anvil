package cmd

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/permission"
	"github.com/stretchr/testify/require"
)

type modePerms struct {
	yolo       config.YoloLevel
	configured bool
	bouncer    permission.BouncerMode
}

func (p *modePerms) PermissionYoloLevel() config.YoloLevel         { return p.yolo }
func (p *modePerms) PermissionSetYoloLevel(level config.YoloLevel) { p.yolo = level }
func (p *modePerms) PermissionBouncerConfigured() bool             { return p.configured }
func (p *modePerms) PermissionBouncerMode() permission.BouncerMode { return p.bouncer }
func (p *modePerms) PermissionSetBouncerMode(mode permission.BouncerMode) {
	if p.configured {
		p.bouncer = mode
	}
}

// watchModes runs m's watch over one tick per entry of attached, each
// tick seeing that many windows, and returns once the last has been seen.
func watchModes(t *testing.T, m hostModes, attached ...int) {
	t.Helper()
	seen := 0
	m.clients = func() int {
		seen++
		return attached[seen-1]
	}
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.watch(ctx, ticks)
	}()
	for range attached {
		ticks <- time.Time{}
	}
	cancel()
	<-done
	require.Len(t, attached, seen, "every tick was seen")
}

func newTestHostModes(t *testing.T, perms *modePerms, clients *atomic.Int32, args ...string) hostModes {
	t.Helper()
	c := newServeTestCommand(t, t.TempDir(), args...)
	m, err := hostModesFor(c, perms, func() int { return int(clients.Load()) })
	require.NoError(t, err)
	return m
}

func TestAHostReturnsToItsOwnModesOnceNoWindowIsAttachedForAWholeTick(t *testing.T) {
	perms := &modePerms{configured: true, bouncer: permission.BouncerOff}
	var clients atomic.Int32
	m := newTestHostModes(t, perms, &clients)
	perms.yolo = config.YoloFull
	perms.bouncer = permission.BouncerEnforce

	watchModes(t, m, 1, 0)
	require.Equal(t, config.YoloFull, perms.yolo, "one quiet tick may be a window reconnecting")

	watchModes(t, m, 0, 0)
	require.Equal(t, config.YoloOff, perms.yolo)
	require.Equal(t, permission.BouncerOff, perms.bouncer)
}

func TestAHostKeepsAWindowsModesWhileWindowsComeAndGo(t *testing.T) {
	tests := map[string][]int{
		"attached throughout":         {1, 1, 1},
		"a window back between ticks": {0, 1, 0},
	}
	for name, attached := range tests {
		t.Run(name, func(t *testing.T) {
			perms := &modePerms{}
			var clients atomic.Int32
			m := newTestHostModes(t, perms, &clients)
			perms.yolo = config.YoloFull

			watchModes(t, m, attached...)

			require.Equal(t, config.YoloFull, perms.yolo)
		})
	}
}

func TestAHostWithoutABouncerReturnsOnlyToItsYolo(t *testing.T) {
	perms := &modePerms{yolo: config.YoloStandard}
	var clients atomic.Int32
	m := newTestHostModes(t, perms, &clients)
	perms.yolo = config.YoloOff

	watchModes(t, m, 0, 0)

	require.Equal(t, config.YoloStandard, perms.yolo, "the host's own level, not off")
	require.Empty(t, perms.bouncer)
}

func TestARestartCarriesTheModesWindowsSetOnlyWhileOneIsAttached(t *testing.T) {
	tests := map[string]struct {
		attached int32
		yolo     config.YoloLevel
		bouncer  permission.BouncerMode
		want     []string
	}{
		"attached, changed":   {attached: 1, yolo: config.YoloFull, bouncer: permission.BouncerEnforce, want: []string{"--window-yolo", "full", "--window-bouncer", "enforce"}},
		"attached, only yolo": {attached: 2, yolo: config.YoloStandard, bouncer: permission.BouncerShadow, want: []string{"--window-yolo", "standard"}},
		"attached, unchanged": {attached: 1, bouncer: permission.BouncerShadow},
		"none attached":       {yolo: config.YoloFull, bouncer: permission.BouncerEnforce},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			perms := &modePerms{configured: true, bouncer: permission.BouncerShadow}
			var clients atomic.Int32
			m := newTestHostModes(t, perms, &clients)
			perms.yolo = tc.yolo
			perms.bouncer = tc.bouncer
			clients.Store(tc.attached)

			require.Equal(t, tc.want, m.windowArgs())
		})
	}
}

func TestAHostRestartedWithAWindowsModesKeepsItsOwnToReturnTo(t *testing.T) {
	perms := &modePerms{configured: true, bouncer: permission.BouncerOff}
	var clients atomic.Int32

	m := newTestHostModes(t, perms, &clients, "--window-yolo", "full", "--window-bouncer", "shadow")

	require.Equal(t, config.YoloFull, perms.yolo)
	require.Equal(t, permission.BouncerShadow, perms.bouncer)
	watchModes(t, m, 0, 0)
	require.Equal(t, config.YoloOff, perms.yolo)
	require.Equal(t, permission.BouncerOff, perms.bouncer)
}

func TestAHostRefusesAnUnknownWindowBouncerMode(t *testing.T) {
	c := newServeTestCommand(t, t.TempDir(), "--window-bouncer", "loud")

	_, err := hostModesFor(c, &modePerms{configured: true}, func() int { return 0 })

	require.ErrorContains(t, err, `unknown bouncer mode "loud"`)
}

// An older host carries a level it can't name, such as yolo auto set by a
// newer window, as "YoloLevel(3)"; refusing it would stop the host on the
// restart that installs the newer build.
func TestAHostStartsAtItsOwnLevelWhenItCantReadAWindowsLevel(t *testing.T) {
	c := newServeTestCommand(t, t.TempDir(), "--window-yolo", "YoloLevel(3)")
	perms := &modePerms{configured: true, yolo: config.YoloStandard}

	_, err := hostModesFor(c, perms, func() int { return 0 })

	require.NoError(t, err)
	require.Equal(t, config.YoloStandard, perms.yolo)
}

func TestAHostChecksForWindowsEveryTenSeconds(t *testing.T) {
	t.Parallel()
	require.Equal(t, 10*time.Second, hostModesTick)
}
