package api_test

import (
	"encoding/json/v2"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/internal/api"
)

func TestExternalContactRoutes(t *testing.T) {
	t.Parallel()
	ts, s := newTestServer(t, nil)
	old, err := s.CreatePerson(t.Context(), "Old", "operator")
	require.NoError(t, err)
	target, err := s.CreatePerson(t.Context(), "Target", "operator")
	require.NoError(t, err)
	path := "/api/v1/people/by-id/" + old.PersonID + "/external-identities"
	request := map[string]any{"system": "msgvault", "archive_id": "archive", "uid": "contact", "uid_state": "current", "display_name_snapshot": "Ada\x00contact"}
	res, body := do(t, ts, http.MethodPut, path, nil, request)
	require.Equal(t, 428, res.StatusCode, body)
	res, body = do(t, ts, http.MethodPut, path, map[string]string{"If-Match": `"1"`}, request)
	require.Equal(t, 200, res.StatusCode, body)
	require.Equal(t, `"2"`, res.Header.Get("ETag"))
	var identity api.ExternalIdentityResponse
	require.NoError(t, json.Unmarshal([]byte(body), &identity))
	require.Equal(t, "vcard_uid", identity.UIDKind)
	require.Equal(t, "Ada\x00contact", identity.DisplayNameSnapshot)
	resolve := "/api/v1/people/resolve-external?system=msgvault&archive_id=archive&uid=contact"
	res, body = do(t, ts, http.MethodGet, resolve, nil, nil)
	require.Equal(t, 200, res.StatusCode, body)
	require.Equal(t, "no-store", res.Header.Get("Cache-Control"))
	request["uid_state"] = "unlinked"
	res, body = do(t, ts, http.MethodPut, path, map[string]string{"If-Match": `"2"`}, request)
	require.Equal(t, 200, res.StatusCode, body)
	require.Equal(t, `"3"`, res.Header.Get("ETag"))
	res, body = do(t, ts, http.MethodGet, resolve, nil, nil)
	require.Equal(t, 404, res.StatusCode, body)
	request["uid_state"] = "current"
	path = "/api/v1/people/by-id/" + target.PersonID + "/external-identities"
	res, body = do(t, ts, http.MethodPut, path, map[string]string{"If-Match": `"1"`}, request)
	require.Equal(t, 200, res.StatusCode, body)
	require.NoError(t, json.Unmarshal([]byte(body), &identity))
	require.Equal(t, old.PersonID, identity.RelinkedFrom)
	aliases := map[string]any{"system": "msgvault", "archive_id": "archive", "surviving_uid": "contact", "retired_uids": []string{"former"}}
	res, body = do(t, ts, http.MethodPost, "/api/v1/people/external-aliases", nil, aliases)
	require.Equal(t, 200, res.StatusCode, body)
	aliases["surviving_uid"] = "former"
	aliases["retired_uids"] = []string{"contact"}
	res, body = do(t, ts, http.MethodPost, "/api/v1/people/external-aliases", nil, aliases)
	require.Equal(t, 409, res.StatusCode, body)
	browser := map[string]string{"X-Api-Key": "", api.WebSessionHeader: issueWebSession(t, ts), "If-Match": `"2"`}
	res, body = do(t, ts, http.MethodPut, path, browser, request)
	require.Equal(t, 403, res.StatusCode, body)
	res, body = do(t, ts, http.MethodGet, resolve, browser, nil)
	require.Equal(t, 403, res.StatusCode, body)
	res, body = do(t, ts, http.MethodPost, "/api/v1/people/external-aliases", browser, aliases)
	require.Equal(t, 403, res.StatusCode, body)
}

func TestExternalContactRetiredAliasCannotBeUnlinked(t *testing.T) {
	t.Parallel()
	ts, s := newTestServer(t, nil)
	old, err := s.CreatePerson(t.Context(), "Old", "operator")
	require.NoError(t, err)
	target, err := s.CreatePerson(t.Context(), "Target", "operator")
	require.NoError(t, err)
	path := "/api/v1/people/by-id/" + old.PersonID + "/external-identities"
	request := map[string]any{"system": "msgvault", "archive_id": "archive", "uid": "old", "uid_state": "current"}
	res, body := do(t, ts, http.MethodPut, path, map[string]string{"If-Match": `"1"`}, request)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	targetPath := "/api/v1/people/by-id/" + target.PersonID + "/external-identities"
	request["uid"] = "new"
	res, body = do(t, ts, http.MethodPut, targetPath, map[string]string{"If-Match": `"1"`}, request)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	aliases := map[string]any{"system": "msgvault", "archive_id": "archive", "surviving_uid": "new", "retired_uids": []string{"old"}}
	res, body = do(t, ts, http.MethodPost, "/api/v1/people/external-aliases", nil, aliases)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	request["uid"] = "old"
	request["uid_state"] = "unlinked"
	res, body = do(t, ts, http.MethodPut, path, map[string]string{"If-Match": `"3"`}, request)
	require.Equal(t, http.StatusNotFound, res.StatusCode, body)
	res, body = do(t, ts, http.MethodGet, "/api/v1/people/resolve-external?system=msgvault&archive_id=archive&uid=old", nil, nil)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	var resolved api.ExternalResolution
	require.NoError(t, json.Unmarshal([]byte(body), &resolved))
	require.Equal(t, target.PersonID, resolved.PersonID)
	require.Equal(t, "new", resolved.ResolvedUID)
	require.True(t, resolved.Forwarded)
	res, body = do(t, ts, http.MethodGet, "/api/v1/people/by-id/"+old.PersonID, nil, nil)
	require.Equal(t, http.StatusOK, res.StatusCode, body)
	require.Equal(t, `"3"`, res.Header.Get("ETag"))
}

func TestExternalAliasReceiptRecovery(t *testing.T) {
	t.Parallel()
	ts, s := newTestServer(t, nil)
	ctx := t.Context()
	old, err := s.CreatePerson(ctx, "Old", "operator")
	require.NoError(t, err)
	other, err := s.CreatePerson(ctx, "Other", "operator")
	require.NoError(t, err)
	path := "/api/v1/people/by-id/" + old.PersonID + "/external-identities"
	req := map[string]any{"system": "msgvault", "archive_id": "archive", "uid": "old", "uid_state": "current", "last_seen_revision": int64(7)}
	res, body := do(t, ts, http.MethodPut, path, map[string]string{"If-Match": `"1"`}, req)
	require.Equal(t, 200, res.StatusCode, body)
	var flat struct {
		PersonRevision int64 `json:"person_revision"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &flat))
	require.Equal(t, int64(2), flat.PersonRevision)
	require.Equal(t, `"2"`, res.Header.Get("ETag"))
	otherPath := "/api/v1/people/by-id/" + other.PersonID + "/external-identities"
	req["uid"] = "new"
	res, body = do(t, ts, http.MethodPut, otherPath, map[string]string{"If-Match": `"1"`}, req)
	require.Equal(t, 200, res.StatusCode, body)
	req["uid_state"] = "unlinked"
	res, body = do(t, ts, http.MethodPut, otherPath, map[string]string{"If-Match": `"2"`}, req)
	require.Equal(t, 200, res.StatusCode, body)
	aliases := map[string]any{"system": "msgvault", "archive_id": "archive", "surviving_uid": "new", "retired_uids": []string{"old"}}
	res, body = do(t, ts, http.MethodPost, "/api/v1/people/external-aliases", nil, aliases)
	require.Equal(t, 200, res.StatusCode, body)
	var receipt struct {
		SurvivingPersonID string `json:"surviving_person_id"`
		RetiredLinks      []struct {
			UID            string `json:"uid"`
			PersonID       string `json:"person_id"`
			PersonRevision int64  `json:"person_revision"`
		} `json:"retired_links"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &receipt))
	require.Empty(t, receipt.SurvivingPersonID)
	require.Len(t, receipt.RetiredLinks, 1)
	require.Equal(t, "old", receipt.RetiredLinks[0].UID)
	require.Equal(t, old.PersonID, receipt.RetiredLinks[0].PersonID)
	require.Equal(t, int64(3), receipt.RetiredLinks[0].PersonRevision)
	res, body = do(t, ts, http.MethodPost, "/api/v1/people/external-aliases", nil, aliases)
	require.Equal(t, 200, res.StatusCode, body)
	require.NoError(t, json.Unmarshal([]byte(body), &receipt))
	require.Len(t, receipt.RetiredLinks, 1)
	require.Equal(t, old.PersonID, receipt.RetiredLinks[0].PersonID)
	require.Equal(t, int64(3), receipt.RetiredLinks[0].PersonRevision)
	req["uid_state"] = "current"
	res, body = do(t, ts, http.MethodPut, path, map[string]string{"If-Match": `"3"`}, req)
	require.Equal(t, 200, res.StatusCode, body)
	res, body = do(t, ts, http.MethodGet, "/api/v1/people/resolve-external?system=msgvault&archive_id=archive&uid=old", nil, nil)
	require.Equal(t, 200, res.StatusCode, body)
	var resolved api.ExternalResolution
	require.NoError(t, json.Unmarshal([]byte(body), &resolved))
	require.Equal(t, old.PersonID, resolved.PersonID)
	require.Equal(t, "new", resolved.ResolvedUID)
	res, body = do(t, ts, http.MethodPost, "/api/v1/people/external-aliases", nil, aliases)
	require.Equal(t, 200, res.StatusCode, body)
	require.NoError(t, json.Unmarshal([]byte(body), &receipt))
	require.Equal(t, old.PersonID, receipt.SurvivingPersonID)
	require.Len(t, receipt.RetiredLinks, 1)
	require.Equal(t, int64(4), receipt.RetiredLinks[0].PersonRevision)
}
