package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/docbank/internal/store"
)

type ExternalIdentityRequest struct {
	System              string `json:"system" enum:"msgvault"`
	ArchiveID           string `json:"archive_id" minLength:"1" maxLength:"128"`
	UID                 string `json:"uid" minLength:"1" maxLength:"256"`
	UIDState            string `json:"uid_state" enum:"current,unlinked"`
	DisplayNameSnapshot string `json:"display_name_snapshot,omitzero"`
	LastSeenRevision    *int64 `json:"last_seen_revision,omitzero" minimum:"0"`
}
type ExternalIdentityResponse struct {
	PersonExternalIdentity

	RelinkedFrom   string `json:"relinked_from,omitzero" format:"uuid"`
	PersonRevision int64  `json:"person_revision" minimum:"1"`
}
type ExternalAliasRequest struct {
	System       string   `json:"system" enum:"msgvault"`
	ArchiveID    string   `json:"archive_id" minLength:"1" maxLength:"128"`
	SurvivingUID string   `json:"surviving_uid" minLength:"1" maxLength:"256"`
	RetiredUIDs  []string `json:"retired_uids" minItems:"1" maxItems:"64"`
}
type ExternalAliasRetiredLink struct {
	UID            string `json:"uid"`
	PersonID       string `json:"person_id" format:"uuid"`
	PersonRevision int64  `json:"person_revision" minimum:"1"`
}
type ExternalAliasResponse struct {
	ExternalAliasRequest

	SurvivingPersonID string                     `json:"surviving_person_id,omitzero" format:"uuid"`
	RetiredLinks      []ExternalAliasRetiredLink `json:"retired_links" maxItems:"64"`
}
type ExternalResolution struct {
	PersonID     string `json:"person_id" format:"uuid"`
	System       string `json:"system"`
	ArchiveID    string `json:"archive_id"`
	RequestedUID string `json:"requested_uid"`
	ResolvedUID  string `json:"resolved_uid"`
	UIDState     string `json:"uid_state"`
	Forwarded    bool   `json:"forwarded"`
}

func registerPersonExternalRoutes(api huma.API, d Deps, g *gate) {
	huma.Register(api, huma.Operation{OperationID: "putPersonExternalIdentity", Method: http.MethodPut, Path: "/api/v1/people/by-id/{person_id}/external-identities", Summary: "Link or unlink a contact"}, func(ctx context.Context, in *struct {
		PersonID string `path:"person_id" format:"uuid"`
		IfMatch  string `header:"If-Match"`
		Body     ExternalIdentityRequest
	}) (*struct {
		ETag string `header:"ETag"`
		Body ExternalIdentityResponse
	}, error) {
		revision, err := parseIfMatch(in.IfMatch)
		if err != nil {
			return nil, err
		}
		var result store.ExternalIdentityLink
		err = g.mutate(ctx, func() error {
			var callErr error
			if in.Body.UIDState == "unlinked" {
				result, callErr = d.Store.UnlinkExternalIdentity(ctx, in.PersonID, in.Body.System, in.Body.ArchiveID, in.Body.UID, revision)
			} else {
				result, callErr = d.Store.LinkExternalIdentity(ctx, store.PersonExternalIdentity{PersonID: in.PersonID, System: in.Body.System, ArchiveID: in.Body.ArchiveID, UID: in.Body.UID, UIDKind: "vcard_uid", UIDState: "current", DisplayNameSnapshot: in.Body.DisplayNameSnapshot, LastSeenRevision: in.Body.LastSeenRevision}, revision)
			}
			return FromStoreError(callErr)
		})
		if err != nil {
			return nil, err
		}
		return &struct {
			ETag string `header:"ETag"`
			Body ExternalIdentityResponse
		}{revisionETag(result.PersonRevision), ExternalIdentityResponse{PersonExternalIdentity: fromStorePersonExternalIdentity(result.PersonExternalIdentity), RelinkedFrom: result.RelinkedFrom, PersonRevision: result.PersonRevision}}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "resolveExternalPerson", Method: http.MethodGet, Path: "/api/v1/people/resolve-external", Summary: "Resolve a contact to a person", Middlewares: huma.Middlewares{noStoreMediaReceipt}}, func(ctx context.Context, in *struct {
		System    string `query:"system"`
		ArchiveID string `query:"archive_id"`
		UID       string `query:"uid"`
	}) (*struct{ Body ExternalResolution }, error) {
		result, err := d.Store.ResolveExternalPersonUID(ctx, in.System, in.ArchiveID, in.UID)
		if err != nil {
			return nil, FromStoreError(err)
		}
		return &struct{ Body ExternalResolution }{ExternalResolution{PersonID: result.PersonID, System: result.System, ArchiveID: result.ArchiveID, RequestedUID: result.RequestedUID, ResolvedUID: result.ResolvedUID, UIDState: result.UIDState, Forwarded: result.Forwarded}}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "recordExternalAliases", Method: http.MethodPost, Path: "/api/v1/people/external-aliases", Summary: "Record merged contact identifiers"}, func(ctx context.Context, in *struct{ Body ExternalAliasRequest }) (*struct{ Body ExternalAliasResponse }, error) {
		var result store.ExternalAliasResult
		err := g.mutate(ctx, func() error {
			var callErr error
			result, callErr = d.Store.RecordExternalUIDAliases(ctx, in.Body.System, in.Body.ArchiveID, in.Body.SurvivingUID, in.Body.RetiredUIDs)
			return FromStoreError(callErr)
		})
		if err != nil {
			return nil, err
		}
		body := ExternalAliasResponse{ExternalAliasRequest: in.Body, SurvivingPersonID: result.SurvivingPersonID, RetiredLinks: make([]ExternalAliasRetiredLink, 0, len(result.RetiredLinks))}
		for _, link := range result.RetiredLinks {
			body.RetiredLinks = append(body.RetiredLinks, ExternalAliasRetiredLink{UID: link.UID, PersonID: link.PersonID, PersonRevision: link.PersonRevision})
		}
		return &struct{ Body ExternalAliasResponse }{body}, nil
	})
}
