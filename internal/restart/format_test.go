package restart_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/Broderick-Westrope/anvil/internal/restart"
	"github.com/stretchr/testify/require"
)

// shape lists t's fields with their types and tags, recursively for
// structs declared in package restart.
func shape(t reflect.Type, b *strings.Builder) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		b.WriteString(t.Kind().String() + ":")
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t.PkgPath() != reflect.TypeFor[restart.Marker]().PkgPath() {
		b.WriteString(t.String() + ";")
		return
	}
	b.WriteString(t.Name() + "{")
	for i := range t.NumField() {
		f := t.Field(i)
		fmt.Fprintf(b, "%s %s ", f.Name, f.Tag)
		shape(f.Type, b)
	}
	b.WriteString("}")
}

// TestTheCarryFormatChangesWithTheCarriedShapes fails when a marker or a
// carried item changes shape: bump restart.CarryFormat, then update want,
// so a host never restarts onto a build that reads them differently.
func TestTheCarryFormatChangesWithTheCarriedShapes(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	for _, typ := range []reflect.Type{
		reflect.TypeFor[restart.Marker](), reflect.TypeFor[restart.DeferredCall](),
		reflect.TypeFor[restart.Prompt](), reflect.TypeFor[restart.Steers](), reflect.TypeFor[restart.Grants](),
	} {
		shape(typ, &b)
	}
	sum := sha256.Sum256([]byte(b.String()))

	got := fmt.Sprintf("%d:%s", restart.CarryFormat, hex.EncodeToString(sum[:8]))

	require.Equal(t, "1:5d78e0fcf99b9b84", got)
}
