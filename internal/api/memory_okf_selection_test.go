package api

import (
	"context"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/store"
)

func TestMemoryOKFSelection(t *testing.T) {
	t.Parallel()
	collection := store.MemoryCollection{CollectionID: "c", VaultID: "v"}
	scope := store.MemoryScope{MemoryCollection: collection, Eligible: func(p string) bool { return p != "ops/SKILL.md" }}
	ref := store.MemoryObservation{CollectionID: "c", VaultID: "v", Path: "ops/a/b.md"}
	d := Deps{}
	d.Cfg.MemoryCuratedPaths = map[string][]string{"c": {"ops/"}}
	r := newOKFResolver(d)
	var calls []string
	r.probe = func(_ context.Context, _ store.MemoryScope, p string) (bool, bool) {
		calls = append(calls, p)
		return p == "ops/SKILL.md", true
	}
	sel := r.resolveOKFSelection(t.Context(), scope, ref)
	require.True(t, sel.Selected)
	require.False(t, sel.OwnershipKnown)
	require.Equal(t, []string{"ops/a/SKILL.md"}, calls)
	scope.Eligible = func(string) bool { return true }
	for _, p := range []string{"ops/a/b.md", "ops/a/c.md"} {
		ref.Path = p
		sel = r.resolveOKFSelection(t.Context(), scope, ref)
		require.True(t, sel.OwnershipKnown)
		require.True(t, sel.SkillResource)
	}
	require.Equal(t, []string{"ops/a/SKILL.md", "ops/SKILL.md"}, calls)
	ref.Path = "ops/a/SKILL.md"
	require.False(t, r.resolveOKFSelection(t.Context(), scope, ref).SkillResource)
	ref.Path = "moved/a.md"
	r.remaining = 0
	sel = r.resolveOKFSelection(t.Context(), scope, ref)
	require.False(t, sel.Selected)
	require.False(t, sel.OwnershipKnown)
	require.Len(t, calls, 2)
}

func TestMemoryOKFAnnotationStates(t *testing.T) {
	t.Parallel()
	ref := store.MemoryObservation{Path: "a.md"}
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	raw := []byte("---\ntype: Guide\nstatus: " + strings.Repeat("secret", 1000) + "\nstale_after: later\n---\n")
	curated := annotateMemoryOKF(ref, raw, false, now)
	require.Equal(t, "malformed", curated.Expiry)
	require.Equal(t, "unknown", curated.Status)
	require.Contains(t, curated.Findings, "base.unknown_status")
	require.Contains(t, curated.Findings, "profile.missing_title")
	for profile, state := range map[string]string{"curated": "unknown", "base": "ordinary"} {
		a := annotateMemoryOKFForSelection(ref, raw, okfSelection{Profile: profile}, now)
		require.Equal(t, state, a.ProfileState)
		require.Equal(t, curated.Kind, a.Kind)
		require.Equal(t, curated.Status, a.Status)
		require.Equal(t, curated.Expiry, a.Expiry)
		require.Equal(t, curated.RecordedTier, a.RecordedTier)
		require.Contains(t, a.Findings, "base.unknown_status")
		data, err := json.Marshal(a)
		require.NoError(t, err)
		require.NotContains(t, string(data), "secret")
		require.NotContains(t, string(data), "profile.")
	}
	plain := annotateMemoryOKF(ref, []byte("---\nstatus: stable\nverified: {by: 'human:a', at: 2026-01-01}\n---\n"), false, now)
	require.Equal(t, "ordinary", plain.ProfileState)
	require.Empty(t, plain.Findings)
	data, err := json.Marshal(plain)
	require.NoError(t, err)
	require.JSONEq(t, `{"kind":"untyped","profile_state":"ordinary","findings":[]}`, string(data))
	selected := annotateMemoryOKF(ref, []byte("plain"), true, now)
	require.Contains(t, selected.Findings, "profile.missing_type")
	for _, name := range []string{"index", "log"} {
		ref.Path = name + ".md"
		a := annotateMemoryOKF(ref, raw, true, now)
		require.Equal(t, name, a.Kind)
		require.Equal(t, "exempt", a.ProfileState)
		require.Empty(t, a.Status)
	}
}

func annotateMemoryOKF(ref store.MemoryObservation, raw []byte, selected bool, now time.Time) MemoryOKFAnnotation {
	return annotateMemoryOKFForSelection(ref, raw, okfSelection{Profile: "curated", Selected: selected, OwnershipKnown: true}, now)
}
