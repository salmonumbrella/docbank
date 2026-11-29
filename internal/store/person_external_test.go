package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document"
)

func checkRecordExternalUIDAliasesPreservesExistingHopBound(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	person, err := s.CreatePerson(ctx, "Example Person", "operator")
	require.NoError(t, err)
	_, err = s.LinkExternalIdentity(ctx, PersonExternalIdentity{PersonID: person.PersonID,
		System: "msgvault", ArchiveID: "example-archive", UID: "uid-32", UIDKind: "vcard_uid", UIDState: "current"}, person.Revision)
	require.NoError(t, err)
	for index := range 32 {
		require.NoError(t, recordExternalUIDAliases(ctx, s, "example-archive",
			fmt.Sprintf("uid-%d", index+1), []string{fmt.Sprintf("uid-%d", index)}))
	}
	_, err = s.ResolveExternalPersonUID(ctx, "msgvault", "example-archive", "uid-0")
	require.NoError(t, err)
	err = recordExternalUIDAliases(ctx, s, "example-archive", "uid-33", []string{"uid-32"})
	require.ErrorContains(t, err, "hop limit")
	resolved, err := s.ResolveExternalPersonUID(ctx, "msgvault", "example-archive", "uid-0")
	require.NoError(t, err)
	require.Equal(t, person.PersonID, resolved.PersonID)
	require.Equal(t, "uid-32", resolved.ResolvedUID)
}

func checkPersonExternalIdentityLimitRejectsNewAndAllowsExistingUpdate(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	t.Parallel()
	s := newStore(t)
	person, err := s.CreatePerson(t.Context(), "Ada", "operator")
	require.NoError(t, err)
	for index := range document.MaxPersonExternalIdentities {
		uid := fmt.Sprintf("uid-%02d", index)
		_, err = s.db.ExecContext(t.Context(), `INSERT INTO person_external_identities(person_id,system,archive_id,uid,uid_kind,uid_state,display_name_snapshot,linked_at,updated_at) VALUES($1,'msgvault','synthetic',$2,'vcard_uid','retired','','2026-09-12T00:00:00Z','2026-09-12T00:00:00Z')`, person.PersonID, uid)
		require.NoError(t, err)
	}
	identity := PersonExternalIdentity{PersonID: person.PersonID, System: "msgvault", ArchiveID: "synthetic",
		UID: "overflow", UIDKind: "vcard_uid", UIDState: "retired"}
	_, err = s.LinkExternalIdentity(t.Context(), identity, person.Revision)
	require.ErrorIs(t, err, ErrPersonIdentityConflict)
	identity.UID = "uid-00"
	identity.DisplayNameSnapshot = "Ada updated"
	updated, err := s.LinkExternalIdentity(t.Context(), identity, person.Revision)
	require.NoError(t, err)
	require.Equal(t, "Ada updated", updated.DisplayNameSnapshot)
}

func checkPersonExternalIdentityForwardsAndHonorsUnlinkedTombstone(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	person, err := s.CreatePerson(ctx, "Ada", "transfer")
	require.NoError(t, err)
	oldIdentity := PersonExternalIdentity{PersonID: person.PersonID, System: "msgvault", ArchiveID: "synthetic",
		UID: "old", UIDKind: "vcard_uid", UIDState: "current", DisplayNameSnapshot: "Ada"}
	_, err = s.LinkExternalIdentity(ctx, oldIdentity, person.Revision)
	require.NoError(t, err)
	person, _, err = s.PersonByID(ctx, person.PersonID)
	require.NoError(t, err)
	require.NoError(t, recordExternalUIDAliases(ctx, s, "synthetic", "middle", []string{"old"}))
	require.NoError(t, recordExternalUIDAliases(ctx, s, "synthetic", "new", []string{"middle"}))
	person, _, err = s.PersonByID(ctx, person.PersonID)
	require.NoError(t, err)
	newIdentity := oldIdentity
	newIdentity.UID = "new"
	_, err = s.LinkExternalIdentity(ctx, newIdentity, person.Revision)
	require.NoError(t, err)
	resolved, err := s.ResolveExternalPersonUID(ctx, "msgvault", "synthetic", "old")
	require.NoError(t, err)
	require.Equal(t, person.PersonID, resolved.PersonID)
	require.Equal(t, "new", resolved.ResolvedUID)
	require.True(t, resolved.Forwarded)

	person, _, err = s.PersonByID(ctx, person.PersonID)
	require.NoError(t, err)
	_, err = s.UnlinkExternalIdentity(ctx, person.PersonID, "msgvault", "synthetic", "new", person.Revision)
	require.NoError(t, err)
	_, err = s.ResolveExternalPersonUID(ctx, "msgvault", "synthetic", "old")
	require.ErrorIs(t, err, ErrNotFound)
}

func checkRecordExternalUIDAliasesRetiresCurrentIdentity(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	t.Parallel()
	for _, targetExists := range []bool{false, true} {
		t.Run(fmt.Sprintf("target exists=%t", targetExists), func(t *testing.T) {
			s := newStore(t)
			ctx := t.Context()
			owner, err := s.CreatePerson(ctx, "Original owner", "operator")
			require.NoError(t, err)
			identity := PersonExternalIdentity{PersonID: owner.PersonID, System: "msgvault", ArchiveID: "synthetic",
				UID: "old", UIDKind: "vcard_uid", UIDState: "current"}
			_, err = s.LinkExternalIdentity(ctx, identity, owner.Revision)
			require.NoError(t, err)
			owner, _, err = s.PersonByID(ctx, owner.PersonID)
			require.NoError(t, err)
			var target Person
			if targetExists {
				target, err = s.CreatePerson(ctx, "Surviving owner", "operator")
				require.NoError(t, err)
				_, err = s.LinkExternalIdentity(ctx, PersonExternalIdentity{PersonID: target.PersonID, System: "msgvault", ArchiveID: "synthetic",
					UID: "new", UIDKind: "vcard_uid", UIDState: "current"}, target.Revision)
				require.NoError(t, err)
			}
			require.NoError(t, recordExternalUIDAliases(ctx, s, "synthetic", "new", []string{"old"}))
			identities, err := s.PersonExternalIdentities(ctx, owner.PersonID)
			require.NoError(t, err)
			require.Len(t, identities, 1)
			require.Equal(t, "retired", identities[0].UIDState)
			keys, err := s.ActorKeysForPerson(ctx, PersonActorKeysRequest{PersonID: owner.PersonID})
			require.NoError(t, err)
			require.Empty(t, keys.Items)
			changed, _, err := s.PersonByID(ctx, owner.PersonID)
			require.NoError(t, err)
			require.Equal(t, owner.Revision+1, changed.Revision)
			_, err = s.LinkExternalIdentity(ctx, identity, owner.Revision)
			require.ErrorIs(t, err, ErrStaleRevision)
			_, err = s.LinkExternalIdentity(ctx, identity, changed.Revision)
			require.ErrorIs(t, err, ErrPersonIdentityConflict)
			_, err = s.UnlinkExternalIdentity(ctx, owner.PersonID, identity.System, identity.ArchiveID, identity.UID, owner.Revision)
			require.ErrorIs(t, err, ErrStaleRevision)
			_, err = s.UnlinkExternalIdentity(ctx, owner.PersonID, identity.System, identity.ArchiveID, identity.UID, changed.Revision)
			require.ErrorIs(t, err, ErrNotFound)
			after, _, err := s.PersonByID(ctx, owner.PersonID)
			require.NoError(t, err)
			require.Equal(t, changed.Revision, after.Revision)
			identities, err = s.PersonExternalIdentities(ctx, owner.PersonID)
			require.NoError(t, err)
			require.Equal(t, "retired", identities[0].UIDState)
			resolved, err := s.ResolveExternalPersonUID(ctx, "msgvault", "synthetic", "old")
			if targetExists {
				require.NoError(t, err)
				require.Equal(t, target.PersonID, resolved.PersonID)
			} else {
				require.ErrorIs(t, err, ErrNotFound)
			}
		})
	}
}

func checkLinkExternalIdentityRejectsCurrentAlias(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	person, err := s.CreatePerson(ctx, "Example Person", "operator")
	require.NoError(t, err)
	require.NoError(t, recordExternalUIDAliases(ctx, s, "synthetic", "new", []string{"old"}))
	_, err = s.LinkExternalIdentity(ctx, PersonExternalIdentity{PersonID: person.PersonID, System: "msgvault", ArchiveID: "synthetic",
		UID: "old", UIDKind: "vcard_uid", UIDState: "current"}, person.Revision)
	require.ErrorIs(t, err, ErrPersonIdentityConflict)
	identities, err := s.PersonExternalIdentities(ctx, person.PersonID)
	require.NoError(t, err)
	require.Empty(t, identities)
}

func checkPersonExternalCurrentIdentityRequiresAliasTransition(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	t.Parallel()
	s := newStore(t)
	person, err := s.CreatePerson(t.Context(), "Ada", "operator")
	require.NoError(t, err)
	identity := PersonExternalIdentity{PersonID: person.PersonID, System: "msgvault", ArchiveID: "synthetic",
		UID: "one", UIDKind: "vcard_uid", UIDState: "current"}
	_, err = s.LinkExternalIdentity(t.Context(), identity, person.Revision)
	require.NoError(t, err)
	person, _, err = s.PersonByID(t.Context(), person.PersonID)
	require.NoError(t, err)
	identity.UID = "two"
	_, err = s.LinkExternalIdentity(t.Context(), identity, person.Revision)
	require.ErrorIs(t, err, ErrPersonIdentityConflict)
	identities, err := s.PersonExternalIdentities(t.Context(), person.PersonID)
	require.NoError(t, err)
	require.Len(t, identities, 1)
	require.Equal(t, "one", identities[0].UID)
	require.Equal(t, "current", identities[0].UIDState)
}

func checkPersonExternalIdentityCannotBeLinkedToAnotherPerson(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	t.Parallel()
	s := newStore(t)
	owner, err := s.CreatePerson(t.Context(), "Owner", "operator")
	require.NoError(t, err)
	other, err := s.CreatePerson(t.Context(), "Other", "operator")
	require.NoError(t, err)
	identity := PersonExternalIdentity{PersonID: owner.PersonID, System: "msgvault", ArchiveID: "synthetic",
		UID: "shared", UIDKind: "vcard_uid", UIDState: "current"}
	_, err = s.LinkExternalIdentity(t.Context(), identity, owner.Revision)
	require.NoError(t, err)
	identity.PersonID = other.PersonID
	_, err = s.LinkExternalIdentity(t.Context(), identity, other.Revision)
	require.ErrorIs(t, err, ErrPersonIdentityConflict)
	resolved, err := s.ResolveExternalPersonUID(t.Context(), "msgvault", "synthetic", "shared")
	require.NoError(t, err)
	require.Equal(t, owner.PersonID, resolved.PersonID)
	unchanged, _, err := s.PersonByID(t.Context(), other.PersonID)
	require.NoError(t, err)
	require.Equal(t, other.Revision, unchanged.Revision)
}

func checkRecordExternalUIDAliasesRetargetsAfterSplit(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	t.Parallel()
	s := newStore(t)
	var people []Person
	for _, uid := range []string{"survivor", "split"} {
		person, err := s.CreatePerson(t.Context(), uid, "transfer")
		require.NoError(t, err)
		_, err = s.LinkExternalIdentity(t.Context(), PersonExternalIdentity{
			PersonID: person.PersonID, System: "msgvault", ArchiveID: "synthetic",
			UID: uid, UIDKind: "vcard_uid", UIDState: "current",
		}, person.Revision)
		require.NoError(t, err)
		people = append(people, person)
	}
	require.NoError(t, recordExternalUIDAliases(t.Context(), s, "synthetic", "survivor", []string{"retired"}))
	resolved, err := s.ResolveExternalPersonUID(t.Context(), "msgvault", "synthetic", "retired")
	require.NoError(t, err)
	require.Equal(t, people[0].PersonID, resolved.PersonID)

	require.NoError(t, recordExternalUIDAliases(t.Context(), s, "synthetic", "split", []string{"retired"}))
	resolved, err = s.ResolveExternalPersonUID(t.Context(), "msgvault", "synthetic", "retired")
	require.NoError(t, err)
	require.Equal(t, people[1].PersonID, resolved.PersonID)
	require.Equal(t, "split", resolved.ResolvedUID)
}

func checkPersonActorKeysPaginationValidatesCursor(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	t.Parallel()
	s := newStore(t)
	person, err := s.CreatePerson(t.Context(), "Ada", "operator")
	require.NoError(t, err)
	for index, address := range []string{"Ada@example.test", "Grace@example.test"} {
		_, err = s.AddPersonIdentity(t.Context(), person.PersonID, person.Revision, PersonIdentity{
			Kind: "email", ValueDisplay: address, Origin: "operator", EvidenceKind: "operator_assertion",
			EvidenceID: "claim-" + string(rune('a'+index)), Confidence: "operator_asserted",
		})
		require.NoError(t, err)
		person, _, err = s.PersonByID(t.Context(), person.PersonID)
		require.NoError(t, err)
	}
	first, err := s.ActorKeysForPerson(t.Context(), PersonActorKeysRequest{PersonID: person.PersonID, Limit: 1})
	require.NoError(t, err)
	require.Equal(t, []string{"email:ada@example.test"}, first.Items)
	require.EqualValues(t, 2, first.Total)
	require.NotEmpty(t, first.NextCursor)
	second, err := s.ActorKeysForPerson(t.Context(), PersonActorKeysRequest{PersonID: person.PersonID, Limit: 1, Cursor: first.NextCursor})
	require.NoError(t, err)
	require.Equal(t, []string{"email:grace@example.test"}, second.Items)
	require.Empty(t, second.NextCursor)
	_, err = s.ActorKeysForPerson(t.Context(), PersonActorKeysRequest{PersonID: person.PersonID, Limit: 1, Cursor: first.NextCursor + "?"})
	require.ErrorIs(t, err, ErrInvalidPerson)
	other, err := s.CreatePerson(t.Context(), "Other", "operator")
	require.NoError(t, err)
	_, err = s.ActorKeysForPerson(t.Context(), PersonActorKeysRequest{PersonID: other.PersonID, Cursor: first.NextCursor})
	require.ErrorIs(t, err, ErrInvalidPerson)
}

func checkRecordExternalUIDAliasesRejectsCycleAtomically(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	t.Parallel()
	s := newStore(t)
	person, err := s.CreatePerson(t.Context(), "Example Person", "operator")
	require.NoError(t, err)
	_, err = s.LinkExternalIdentity(t.Context(), PersonExternalIdentity{PersonID: person.PersonID,
		System: "msgvault", ArchiveID: "synthetic", UID: "extra", UIDKind: "vcard_uid", UIDState: "current"}, person.Revision)
	require.NoError(t, err)
	person, _, err = s.PersonByID(t.Context(), person.PersonID)
	require.NoError(t, err)
	require.NoError(t, recordExternalUIDAliases(t.Context(), s, "synthetic", "b", []string{"a"}))
	require.NoError(t, recordExternalUIDAliases(t.Context(), s, "synthetic", "a", []string{"c"}))
	var epoch int64
	require.NoError(t, s.db.QueryRowContext(t.Context(), `SELECT binding_epoch FROM document_people_state WHERE singleton=1`).Scan(&epoch))
	err = recordExternalUIDAliases(t.Context(), s, "synthetic", "c", []string{"extra", "a"})
	require.ErrorContains(t, err, "cycle")
	var count int
	require.NoError(t, s.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM person_external_uid_aliases WHERE retired_uid='extra'`).Scan(&count))
	require.Zero(t, count)
	var target string
	require.NoError(t, s.db.QueryRowContext(t.Context(), `SELECT surviving_uid FROM person_external_uid_aliases WHERE retired_uid='a'`).Scan(&target))
	require.Equal(t, "b", target)
	var unchangedEpoch int64
	require.NoError(t, s.db.QueryRowContext(t.Context(), `SELECT binding_epoch FROM document_people_state WHERE singleton=1`).Scan(&unchangedEpoch))
	require.Equal(t, epoch, unchangedEpoch)
	identities, err := s.PersonExternalIdentities(t.Context(), person.PersonID)
	require.NoError(t, err)
	require.Len(t, identities, 1)
	require.Equal(t, "current", identities[0].UIDState)
	unchanged, _, err := s.PersonByID(t.Context(), person.PersonID)
	require.NoError(t, err)
	require.Equal(t, person.Revision, unchanged.Revision)
}

func checkActorKeysForPersonForwardsMergedPersonID(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	t.Parallel()
	s := newStore(t)
	survivor, err := s.CreatePerson(t.Context(), "Survivor", "operator")
	require.NoError(t, err)
	absorbed, err := s.CreatePerson(t.Context(), "Absorbed", "operator")
	require.NoError(t, err)
	absorbed, _ = addTestPersonIdentity(t, s, absorbed, "email", "absorbed@example.test", "absorbed-email")
	operationID, err := newUUIDv4()
	require.NoError(t, err)
	_, err = s.MergePersons(t.Context(), survivor.PersonID, absorbed.PersonID, operationID, survivor.Revision, absorbed.Revision)
	require.NoError(t, err)
	page, err := s.ActorKeysForPerson(t.Context(), PersonActorKeysRequest{PersonID: absorbed.PersonID, Limit: 10})
	require.NoError(t, err)
	require.Equal(t, []string{"email:absorbed@example.test"}, page.Items)
}

func checkExternalIdentityRelink(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	s := newStore(t)
	ctx := t.Context()
	old, err := s.CreatePerson(ctx, "Old", "operator")
	require.NoError(t, err)
	target, err := s.CreatePerson(ctx, "Target", "operator")
	require.NoError(t, err)
	identity := PersonExternalIdentity{PersonID: old.PersonID, System: "msgvault", ArchiveID: "archive", UID: "contact", UIDKind: "vcard_uid", UIDState: "current", DisplayNameSnapshot: "Ada\x00contact"}
	linked, err := s.LinkExternalIdentity(ctx, identity, old.Revision)
	require.NoError(t, err)
	require.Equal(t, int64(2), linked.PersonRevision)
	_, err = s.UnlinkExternalIdentity(ctx, target.PersonID, identity.System, identity.ArchiveID, identity.UID, target.Revision)
	require.ErrorIs(t, err, ErrNotFound)
	unlinked, err := s.UnlinkExternalIdentity(ctx, old.PersonID, identity.System, identity.ArchiveID, identity.UID, linked.PersonRevision)
	require.NoError(t, err)
	require.Equal(t, int64(3), unlinked.PersonRevision)
	identity.PersonID = target.PersonID
	_, err = s.LinkExternalIdentity(ctx, identity, target.Revision+1)
	require.ErrorIs(t, err, ErrStaleRevision)
	moved, err := s.LinkExternalIdentity(ctx, identity, target.Revision)
	require.NoError(t, err)
	require.Equal(t, old.PersonID, moved.RelinkedFrom)
	require.Equal(t, int64(2), moved.PersonRevision)
	require.Equal(t, "Ada\x00contact", moved.DisplayNameSnapshot)
	old, _, err = s.PersonByID(ctx, old.PersonID)
	require.NoError(t, err)
	require.Equal(t, int64(4), old.Revision)
	resolved, err := s.ResolveExternalPersonUID(ctx, identity.System, identity.ArchiveID, identity.UID)
	require.NoError(t, err)
	require.Equal(t, target.PersonID, resolved.PersonID)
	require.NoError(t, recordExternalUIDAliases(ctx, s, "archive", "survivor", []string{"retired"}))
	require.ErrorIs(t, recordExternalUIDAliases(ctx, s, "archive", "retired", []string{"survivor"}), ErrPersonIdentityConflict)
}

func checkExternalRelinkLimit(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	s := newStore(t)
	ctx := t.Context()
	old, err := s.CreatePerson(ctx, "Old", "operator")
	require.NoError(t, err)
	target, err := s.CreatePerson(ctx, "Target", "operator")
	require.NoError(t, err)
	source := PersonExternalIdentity{PersonID: old.PersonID, System: "msgvault", ArchiveID: "source", UID: "uid", UIDKind: "vcard_uid", UIDState: "current"}
	linked, err := s.LinkExternalIdentity(ctx, source, old.Revision)
	require.NoError(t, err)
	_, err = s.UnlinkExternalIdentity(ctx, old.PersonID, source.System, source.ArchiveID, source.UID, linked.PersonRevision)
	require.NoError(t, err)
	for i := range 63 {
		_, err = s.LinkExternalIdentity(ctx, PersonExternalIdentity{PersonID: target.PersonID, System: "msgvault", ArchiveID: fmt.Sprintf("archive-%d", i), UID: "uid", UIDKind: "vcard_uid", UIDState: "current"}, target.Revision)
		require.NoError(t, err)
		target.Revision++
	}
	source.PersonID = target.PersonID
	moved, err := s.LinkExternalIdentity(ctx, source, target.Revision)
	require.NoError(t, err)
	require.Equal(t, old.PersonID, moved.RelinkedFrom)
	second := source
	second.PersonID = old.PersonID
	second.ArchiveID = "second"
	old, _, err = s.PersonByID(ctx, old.PersonID)
	require.NoError(t, err)
	linked, err = s.LinkExternalIdentity(ctx, second, old.Revision)
	require.NoError(t, err)
	_, err = s.UnlinkExternalIdentity(ctx, old.PersonID, second.System, second.ArchiveID, second.UID, linked.PersonRevision)
	require.NoError(t, err)
	second.PersonID = target.PersonID
	_, err = s.LinkExternalIdentity(ctx, second, moved.PersonRevision)
	require.ErrorIs(t, err, ErrPersonIdentityConflict)
	identities, err := s.PersonExternalIdentities(ctx, old.PersonID)
	require.NoError(t, err)
	require.Len(t, identities, 1)
	require.Equal(t, "unlinked", identities[0].UIDState)
}

func checkRetirePersonReleasesExternalIdentity(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	s := newStore(t)
	ctx := t.Context()
	old, err := s.CreatePerson(ctx, "Old", "operator")
	require.NoError(t, err)
	target, err := s.CreatePerson(ctx, "Target", "operator")
	require.NoError(t, err)
	other, err := s.CreatePerson(ctx, "Other", "operator")
	require.NoError(t, err)
	identity := PersonExternalIdentity{PersonID: old.PersonID, System: "msgvault", ArchiveID: "archive", UID: "former", UIDKind: "vcard_uid", UIDState: "current"}
	linked, err := s.LinkExternalIdentity(ctx, identity, old.Revision)
	require.NoError(t, err)
	require.NoError(t, recordExternalUIDAliases(ctx, s, "archive", "current", []string{"former"}))
	old, _, err = s.PersonByID(ctx, old.PersonID)
	require.NoError(t, err)
	require.Equal(t, linked.PersonRevision+1, old.Revision)
	identity.UID = "current"
	linked, err = s.LinkExternalIdentity(ctx, identity, old.Revision)
	require.NoError(t, err)
	_, err = s.LinkExternalIdentity(ctx, PersonExternalIdentity{PersonID: other.PersonID, System: "msgvault", ArchiveID: "archive", UID: "other", UIDKind: "vcard_uid", UIDState: "current"}, other.Revision)
	require.NoError(t, err)
	retired, err := s.RetirePerson(ctx, old.PersonID, linked.PersonRevision)
	require.NoError(t, err)
	require.Equal(t, linked.PersonRevision+1, retired.Revision)
	for _, uid := range []string{"former", "current"} {
		_, err = s.ResolveExternalPersonUID(ctx, "msgvault", "archive", uid)
		require.ErrorIs(t, err, ErrNotFound)
	}
	var state, updated string
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT uid_state,updated_at FROM person_external_identities WHERE person_id=$1 AND uid=$2`, old.PersonID, "current").Scan(&state, &updated))
	require.Equal(t, "unlinked", state)
	require.Equal(t, retired.UpdatedAt, updated)
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT uid_state FROM person_external_identities WHERE person_id=$1 AND uid=$2`, old.PersonID, "former").Scan(&state))
	require.Equal(t, "retired", state)
	identity.PersonID = target.PersonID
	moved, err := s.LinkExternalIdentity(ctx, identity, target.Revision)
	require.NoError(t, err)
	require.Equal(t, old.PersonID, moved.RelinkedFrom)
	require.Equal(t, target.Revision+1, moved.PersonRevision)
	var oldRevision int64
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT revision FROM persons WHERE person_id=$1`, old.PersonID).Scan(&oldRevision))
	require.Equal(t, retired.Revision+1, oldRevision)
	resolved, err := s.ResolveExternalPersonUID(ctx, "msgvault", "archive", "former")
	require.NoError(t, err)
	require.Equal(t, target.PersonID, resolved.PersonID)
	require.Equal(t, "current", resolved.ResolvedUID)
	require.True(t, resolved.Forwarded)
	resolved, err = s.ResolveExternalPersonUID(ctx, "msgvault", "archive", "other")
	require.NoError(t, err)
	require.Equal(t, other.PersonID, resolved.PersonID)
}

func checkExternalAliasReplayPreservesPublishedHead(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	s := newStore(t)
	ctx := t.Context()
	owner, err := s.CreatePerson(ctx, "Alias owner", "operator")
	require.NoError(t, err)
	_, err = s.LinkExternalIdentity(ctx, PersonExternalIdentity{PersonID: owner.PersonID, System: "msgvault", ArchiveID: "archive", UID: "old", UIDKind: "vcard_uid", UIDState: "current"}, owner.Revision)
	require.NoError(t, err)
	var initialEpoch, insertedEpoch int64
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT binding_epoch FROM document_people_state WHERE singleton=1`).Scan(&initialEpoch))
	require.NoError(t, recordExternalUIDAliases(ctx, s, "archive", "new", []string{"old"}))
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT binding_epoch FROM document_people_state WHERE singleton=1`).Scan(&insertedEpoch))
	require.Equal(t, initialEpoch+1, insertedEpoch)
	owner, _, err = s.PersonByID(ctx, owner.PersonID)
	require.NoError(t, err)
	const observed = "2020-01-01T00:00:00Z"
	_, err = s.db.ExecContext(ctx, `UPDATE person_external_uid_aliases SET observed_at=$1 WHERE system=$2 AND archive_id=$3 AND retired_uid=$4`, observed, "msgvault", "archive", "old")
	require.NoError(t, err)
	version := seedDocumentPeopleEvent(t, s, "unrelated.txt", "a1", nil)
	input, err := s.PrepareDocumentPeopleInputs(ctx, version.ID)
	require.NoError(t, err)
	head, err := s.PublishDocumentPeople(ctx, documentPeoplePublicationForInput(t, input))
	require.NoError(t, err)
	var epoch int64
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT binding_epoch FROM document_people_state WHERE singleton=1`).Scan(&epoch))
	require.NoError(t, recordExternalUIDAliases(ctx, s, "archive", "new", []string{"old"}))
	var afterEpoch, afterRevision int64
	var afterObserved string
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT binding_epoch FROM document_people_state WHERE singleton=1`).Scan(&afterEpoch))
	require.Equal(t, epoch, afterEpoch)
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT observed_at FROM person_external_uid_aliases WHERE system=$1 AND archive_id=$2 AND retired_uid=$3`, "msgvault", "archive", "old").Scan(&afterObserved))
	require.Equal(t, observed, afterObserved)
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT revision FROM persons WHERE person_id=$1`, owner.PersonID).Scan(&afterRevision))
	require.Equal(t, owner.Revision, afterRevision)
	_, afterHead, err := s.DocumentPeopleForVersion(ctx, version.ID)
	require.NoError(t, err)
	require.Equal(t, head, afterHead)
	require.NoError(t, recordExternalUIDAliases(ctx, s, "archive", "other", []string{"old"}))
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT binding_epoch FROM document_people_state WHERE singleton=1`).Scan(&afterEpoch))
	require.Equal(t, epoch+1, afterEpoch)
	var destination string
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT surviving_uid,observed_at FROM person_external_uid_aliases WHERE system=$1 AND archive_id=$2 AND retired_uid=$3`, "msgvault", "archive", "old").Scan(&destination, &afterObserved))
	require.Equal(t, "other", destination)
	require.NotEqual(t, observed, afterObserved)
	retargetObserved := afterObserved
	_, _, err = s.DocumentPeopleForVersion(ctx, version.ID)
	require.ErrorIs(t, err, ErrNotFound)
	// Imported legacy state may contain a current identity alongside an existing alias.
	_, err = s.db.ExecContext(ctx, `UPDATE person_external_identities SET uid_state='current' WHERE person_id=$1 AND uid=$2`, owner.PersonID, "old")
	require.NoError(t, err)
	require.NoError(t, recordExternalUIDAliases(ctx, s, "archive", "other", []string{"old"}))
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT binding_epoch FROM document_people_state WHERE singleton=1`).Scan(&afterEpoch))
	require.Equal(t, epoch+2, afterEpoch)
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT revision FROM persons WHERE person_id=$1`, owner.PersonID).Scan(&afterRevision))
	require.Equal(t, owner.Revision+1, afterRevision)
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT observed_at FROM person_external_uid_aliases WHERE system=$1 AND archive_id=$2 AND retired_uid=$3`, "msgvault", "archive", "old").Scan(&afterObserved))
	require.Equal(t, retargetObserved, afterObserved)
	var state string
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT uid_state FROM person_external_identities WHERE person_id=$1 AND uid=$2`, owner.PersonID, "old").Scan(&state))
	require.Equal(t, "retired", state)
}

func recordExternalUIDAliases(ctx context.Context, s *Store, archiveID, survivingUID string, retiredUIDs []string) error {
	_, err := s.RecordExternalUIDAliases(ctx, "msgvault", archiveID, survivingUID, retiredUIDs)
	return err
}

func checkExternalAliasReceiptRecovery(t *testing.T, newStore func(*testing.T) *Store) {
	t.Helper()
	s := newStore(t)
	ctx := t.Context()
	owner, err := s.CreatePerson(ctx, "Owner", "operator")
	require.NoError(t, err)
	survivorOwner, err := s.CreatePerson(ctx, "Other", "operator")
	require.NoError(t, err)
	identity := PersonExternalIdentity{PersonID: owner.PersonID, System: "msgvault", ArchiveID: "archive", UID: "old", UIDKind: "vcard_uid", UIDState: "current"}
	linked, err := s.LinkExternalIdentity(ctx, identity, owner.Revision)
	require.NoError(t, err)
	survivor := identity
	survivor.PersonID = survivorOwner.PersonID
	survivor.UID = "new"
	otherLink, err := s.LinkExternalIdentity(ctx, survivor, survivorOwner.Revision)
	require.NoError(t, err)
	_, err = s.UnlinkExternalIdentity(ctx, survivorOwner.PersonID, "msgvault", "archive", "new", otherLink.PersonRevision)
	require.NoError(t, err)
	result, err := s.RecordExternalUIDAliases(ctx, "msgvault", "archive", "new", []string{"old", "old"})
	require.NoError(t, err)
	require.Empty(t, result.SurvivingPersonID)
	require.Equal(t, []ExternalAliasRetiredLink{{UID: "old", PersonID: owner.PersonID, PersonRevision: linked.PersonRevision + 1}}, result.RetiredLinks)
	replay, err := s.RecordExternalUIDAliases(ctx, "msgvault", "archive", "new", []string{"old"})
	require.NoError(t, err)
	require.Equal(t, result.RetiredLinks, replay.RetiredLinks)
	_, err = s.ResolveExternalPersonUID(ctx, "msgvault", "archive", "old")
	require.ErrorIs(t, err, ErrNotFound)
	identity.UID = "new"
	moved, err := s.LinkExternalIdentity(ctx, identity, result.RetiredLinks[0].PersonRevision)
	require.NoError(t, err)
	require.Equal(t, survivorOwner.PersonID, moved.RelinkedFrom)
	replay, err = s.RecordExternalUIDAliases(ctx, "msgvault", "archive", "new", []string{"old"})
	require.NoError(t, err)
	require.Equal(t, owner.PersonID, replay.SurvivingPersonID)
	require.Equal(t, []ExternalAliasRetiredLink{{UID: "old", PersonID: owner.PersonID, PersonRevision: moved.PersonRevision}}, replay.RetiredLinks)
	resolved, err := s.ResolveExternalPersonUID(ctx, "msgvault", "archive", "old")
	require.NoError(t, err)
	require.Equal(t, owner.PersonID, resolved.PersonID)

	second, err := s.CreatePerson(ctx, "Second", "operator")
	require.NoError(t, err)
	secondIdentity := PersonExternalIdentity{PersonID: second.PersonID, System: "msgvault", ArchiveID: "archive", UID: "second", UIDKind: "vcard_uid", UIDState: "current"}
	secondLink, err := s.LinkExternalIdentity(ctx, secondIdentity, second.Revision)
	require.NoError(t, err)
	unlinkedOwner, err := s.CreatePerson(ctx, "Unlinked", "operator")
	require.NoError(t, err)
	unlinkedIdentity := PersonExternalIdentity{PersonID: unlinkedOwner.PersonID, System: "msgvault", ArchiveID: "archive", UID: "unlinked", UIDKind: "vcard_uid", UIDState: "current"}
	unlinkedLink, err := s.LinkExternalIdentity(ctx, unlinkedIdentity, unlinkedOwner.Revision)
	require.NoError(t, err)
	_, err = s.UnlinkExternalIdentity(ctx, unlinkedOwner.PersonID, "msgvault", "archive", "unlinked", unlinkedLink.PersonRevision)
	require.NoError(t, err)
	retarget, err := s.RecordExternalUIDAliases(ctx, "msgvault", "archive", "newer", []string{"second", "unlinked", "old", "second", "missing"})
	require.NoError(t, err)
	require.Equal(t, []ExternalAliasRetiredLink{
		{UID: "second", PersonID: second.PersonID, PersonRevision: secondLink.PersonRevision + 1},
		{UID: "old", PersonID: owner.PersonID, PersonRevision: moved.PersonRevision},
	}, retarget.RetiredLinks)

	mergedOwner, err := s.CreatePerson(ctx, "Merged owner", "operator")
	require.NoError(t, err)
	operationID, err := newUUIDv4()
	require.NoError(t, err)
	merged, err := s.MergePersons(ctx, mergedOwner.PersonID, second.PersonID, operationID, mergedOwner.Revision, retarget.RetiredLinks[0].PersonRevision)
	require.NoError(t, err)
	replay, err = s.RecordExternalUIDAliases(ctx, "msgvault", "archive", "newer", []string{"second", "old", "second", "missing"})
	require.NoError(t, err)
	require.Equal(t, mergedOwner.PersonID, replay.RetiredLinks[0].PersonID)
	require.Equal(t, merged.SurvivorRevisionAfter, replay.RetiredLinks[0].PersonRevision)
	_, err = s.RetirePerson(ctx, mergedOwner.PersonID, merged.SurvivorRevisionAfter)
	require.NoError(t, err)
	replay, err = s.RecordExternalUIDAliases(ctx, "msgvault", "archive", "newer", []string{"second", "old", "missing"})
	require.NoError(t, err)
	require.Equal(t, []ExternalAliasRetiredLink{{UID: "old", PersonID: owner.PersonID, PersonRevision: moved.PersonRevision}}, replay.RetiredLinks)
}
