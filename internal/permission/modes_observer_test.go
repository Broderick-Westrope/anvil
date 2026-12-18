package permission

import (
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/stretchr/testify/require"
)

var _ ModesObservable = (*permissionService)(nil)

// modesSeen is what a modes observer read from inside its callback.
type modesSeen struct {
	yolo    config.YoloLevel
	bouncer BouncerMode
}

func observeModes(svc *permissionService) *[]modesSeen {
	var seen []modesSeen
	svc.SetModesObserver(func() {
		seen = append(seen, modesSeen{yolo: svc.YoloLevel(), bouncer: svc.BouncerMode()})
	})
	return &seen
}

func TestModesObserver_YoloChangeNotifiesWithNewValue(t *testing.T) {
	t.Parallel()
	h := newBouncerHarness(t, nil, "", nil, nil)
	seen := observeModes(h.svc)

	h.svc.SetYoloLevel(config.YoloStandard)
	h.svc.SetYoloLevel(config.YoloStandard)
	h.svc.SetYoloLevel(config.YoloFull)

	require.Equal(t, []modesSeen{
		{yolo: config.YoloStandard, bouncer: BouncerOff},
		{yolo: config.YoloFull, bouncer: BouncerOff},
	}, *seen)
}

func TestModesObserver_BouncerChangeNotifiesWithNewValue(t *testing.T) {
	t.Parallel()
	h := newBouncerHarness(t, &fakeBouncer{outcome: AssessAllow}, BouncerOff, nil, nil)
	seen := observeModes(h.svc)

	h.svc.SetBouncerMode(BouncerShadow)
	h.svc.SetBouncerMode(BouncerShadow)
	h.svc.SetBouncerMode("bogus")
	h.svc.SetBouncerMode(BouncerEnforce)

	require.Equal(t, []modesSeen{
		{yolo: config.YoloOff, bouncer: BouncerShadow},
		{yolo: config.YoloOff, bouncer: BouncerEnforce},
	}, *seen)
}

func TestModesObserver_NoBouncerAndNilObserverStaySilent(t *testing.T) {
	t.Parallel()
	h := newBouncerHarness(t, nil, "", nil, nil)
	seen := observeModes(h.svc)
	h.svc.SetBouncerMode(BouncerEnforce)
	require.Empty(t, *seen)

	h.svc.SetModesObserver(nil)
	h.svc.SetYoloLevel(config.YoloFull)
	require.Empty(t, *seen)
	require.Equal(t, config.YoloFull, h.svc.YoloLevel())
}
