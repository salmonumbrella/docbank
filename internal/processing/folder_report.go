package processing

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/store"
)

const (
	consentStateActive  = "active"
	processingEmbedding = "embedding"
)

// FolderStage is an aggregate, path-free view of one automatic folder stage.
// Counts are durable and therefore remain meaningful after a daemon restart.
type FolderStage struct {
	Name      string
	Pending   int
	Blocked   int
	Failed    int
	Completed int
}

// FolderPlan previews the ordinary profile lane for one folder. It is
// read-only: it neither writes config nor grants consent.
type FolderPlan struct {
	VaultUID             string
	Path                 string
	NodeID               int64
	Profile              string
	ProfileFingerprint   string
	EligibleMediaTypes   []string
	Flow                 []FlowHop
	RetainedClasses      []string
	ConsentState         string
	PendingDocuments     int
	UninspectedDocuments int
	Stages               []FolderStage
}

// PlanFolder previews the profile's ordinary processing lane below a live
// folder. A missing folder is an empty scope so operators can review a route
// before importing its first file; a file path is rejected.
func (service *Service) PlanFolder(ctx context.Context, folderPath, name string) (FolderPlan, error) {
	profile, ok := service.profiles[name]
	if !ok {
		return FolderPlan{}, ErrProfileNotConfigured
	}
	if profile.provider == nil || profile.portable.Rendition == nil {
		return FolderPlan{}, fmt.Errorf("%w: folder processing requires an executable rendition provider", ErrProfileNotConfigured)
	}
	plan := FolderPlan{VaultUID: service.catalog.VaultID(), Path: folderPath, Profile: name,
		ProfileFingerprint: profile.record.Fingerprint}
	if node, err := service.catalog.NodeByPath(ctx, folderPath); err == nil {
		if !node.IsDir() {
			return FolderPlan{}, fmt.Errorf("processing folder %q: %w", folderPath, store.ErrNotDir)
		}
		plan.NodeID = node.ID
	} else if !errors.Is(err, store.ErrNotFound) {
		return FolderPlan{}, err
	}

	input := profileRenditionInput(profile)
	for _, format := range profile.provider.Descriptor().SupportedFormats {
		if format.InputKind == input {
			plan.EligibleMediaTypes = append(plan.EligibleMediaTypes, format.MediaType)
		}
	}
	plan.EligibleMediaTypes = sortedUnique(plan.EligibleMediaTypes)
	source, err := service.planForSource(ctx, Selector{Profile: name}, store.Node{}, store.ContentVersion{}, profile)
	if err != nil {
		return FolderPlan{}, err
	}
	for _, hop := range source.Flow {
		if hop.Capability == "rendition" || hop.Capability == processingEmbedding && slices.Contains(hop.InputClasses, string(document.EmbeddingInputRenditionChunk)) {
			// A folder preview describes the disclosure, not one source file.
			hop.Filename = ""
			plan.Flow = append(plan.Flow, hop)
		}
	}
	plan.RetainedClasses = source.RetainedClasses
	plan.ConsentState, err = service.profileConsentState(ctx, profile)
	if err != nil {
		return FolderPlan{}, err
	}

	if plan.NodeID != 0 {
		bindings := make([]string, 0, len(profile.portable.Embeddings))
		for _, binding := range profile.portable.Embeddings {
			if binding.InputKind == document.EmbeddingInputRenditionChunk {
				bindings = append(bindings, binding.Name)
			}
		}
		report, reportErr := service.catalog.FolderProcessingReport(ctx, profile.record.Fingerprint,
			[]int64{plan.NodeID}, plan.EligibleMediaTypes, bindings)
		if reportErr != nil {
			return FolderPlan{}, reportErr
		}
		plan.PendingDocuments = report.PendingDocuments
		plan.UninspectedDocuments = report.UninspectedDocuments
		if plan.ConsentState != consentStateActive {
			// The ordinary profile grant covers both provider stages. Existing
			// retained outputs remain completed; work without output is blocked
			// until the operator grants or renews that profile consent.
			report.Rendition.Blocked += report.Rendition.Pending
			report.Rendition.Pending = 0
			report.Embedding.Blocked += report.Embedding.Pending
			report.Embedding.Pending = 0
		}
		plan.Stages = []FolderStage{
			{Name: "conversion", Pending: report.Rendition.Pending, Blocked: report.Rendition.Blocked,
				Failed: report.Rendition.Failed, Completed: report.Rendition.Completed},
			{Name: processingEmbedding, Pending: report.Embedding.Pending, Blocked: report.Embedding.Blocked,
				Failed: report.Embedding.Failed, Completed: report.Embedding.Completed},
		}
	} else {
		plan.Stages = []FolderStage{{Name: "conversion"}, {Name: processingEmbedding}}
	}
	return plan, nil
}

func (service *Service) profileConsentState(ctx context.Context, profile configuredProfile) (string, error) {
	state := consentStateActive
	for _, request := range service.profileConsentRequests(profile) {
		_, err := service.catalog.AuthorizeProviderOperation(ctx, request)
		current, stateErr := processingConsentState(err)
		if stateErr != nil {
			return "", stateErr
		}
		if current == "revoked" || current == "expired" && state != "revoked" || state == consentStateActive {
			state = current
		}
	}
	return state, nil
}
