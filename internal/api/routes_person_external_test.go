package api_test

import (
	"encoding/json/v2"
	"net/http"
	"strconv"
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
	request := map[string]any{"system": "msgvault", "archive_id": "archive", "uid": "contact", "uid_state": "current", "display_name_snapshot": "Ada\x00contact", "last_seen_revision": int64(7)}
	res, body := do(t, ts, http.MethodPut, path, nil, request)
	require.Equal(t, 428, res.StatusCode, body)
	res, body = do(t, ts, http.MethodPut, path, map[string]string{"If-Match": `"1"`}, request)
	require.Equal(t, 200, res.StatusCode, body)
	require.Equal(t, `"2"`, res.Header.Get("ETag"))
	var identity api.ExternalIdentityResponse
	require.NoError(t, json.Unmarshal([]byte(body), &identity))
	require.Equal(t, "vcard_uid", identity.UIDKind)
	require.Equal(t, "Ada\x00contact", identity.DisplayNameSnapshot)
	require.NotNil(t, identity.LastSeenRevision)
	require.Equal(t, int64(7), *identity.LastSeenRevision)
	require.Equal(t, int64(2), identity.PersonRevision)
	require.Equal(t, strconv.Quote(strconv.FormatInt(identity.PersonRevision, 10)), res.Header.Get("ETag"))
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
	var receipt api.ExternalAliasResponse
	require.NoError(t, json.Unmarshal([]byte(body), &receipt))
	require.Equal(t, target.PersonID, receipt.SurvivingPersonID)
	require.NotNil(t, receipt.RetiredLinks)
	require.Empty(t, receipt.RetiredLinks)
	aliases["surviving_uid"] = "former"
	aliases["retired_uids"] = []string{"contact"}
	res, body = do(t, ts, http.MethodPost, "/api/v1/people/external-aliases", nil, aliases)
	require.Equal(t, 409, res.StatusCode, body)
	aliases["surviving_uid"] = "new"
	res, body = do(t, ts, http.MethodPost, "/api/v1/people/external-aliases", nil, aliases)
	require.Equal(t, 200, res.StatusCode, body)
	var raw map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &raw))
	require.NotContains(t, raw, "surviving_person_id")
	require.NoError(t, json.Unmarshal([]byte(body), &receipt))
	require.Equal(t, []api.ExternalAliasRetiredLink{{UID: "contact", PersonID: target.PersonID, PersonRevision: 3}}, receipt.RetiredLinks)
	browser := map[string]string{"X-Api-Key": "", api.WebSessionHeader: issueWebSession(t, ts), "If-Match": `"2"`}
	res, body = do(t, ts, http.MethodPut, path, browser, request)
	require.Equal(t, 403, res.StatusCode, body)
	res, body = do(t, ts, http.MethodGet, resolve, browser, nil)
	require.Equal(t, 403, res.StatusCode, body)
	res, body = do(t, ts, http.MethodPost, "/api/v1/people/external-aliases", browser, aliases)
	require.Equal(t, 403, res.StatusCode, body)
}
