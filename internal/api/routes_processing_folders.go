package api

import (
	"context"
	"net/http"
	"sort"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/docbank/internal/config"
)

const processingFolderPlansPath = "/api/v1/processing/folder-plans"

func registerProcessingFolderRoutes(api huma.API, d Deps) {
	type input struct{ Body ProcessingFolderPlanRequest }
	type output struct{ Body ProcessingFolderPlan }
	huma.Register(api, huma.Operation{
		OperationID: "planProcessingFolder", Method: http.MethodPost,
		Path:        processingFolderPlansPath,
		Summary:     "Preview automatic processing for one folder",
		Description: "Read-only preview of the configured profile disclosure, consent state, scope count, and durable conversion and embedding stage counts.",
	}, func(ctx context.Context, in *input) (*output, error) {
		if d.Processing == nil {
			return nil, processingUnavailable()
		}
		for _, folder := range d.Cfg.ProcessingFolders {
			if folder.Path == in.Body.Path && folder.Profile != in.Body.Profile {
				return nil, NewError(http.StatusUnprocessableEntity, "invalid_processing_folder",
					"processing folder path is already routed to profile "+folder.Profile)
			}
		}
		// A production daemon has the profile in Config, so validate the same
		// route constraints startup uses. Embedded callers may supply an
		// executable Service without a TOML profile map; PlanFolder still
		// validates the executable profile and keeps this preview read-only.
		if _, profileErr := d.Cfg.ProcessingProfile(in.Body.Profile); profileErr == nil {
			if err := d.Cfg.ValidateProcessingFolder(config.ProcessingFolderConfig{Path: in.Body.Path, Profile: in.Body.Profile}); err != nil {
				return nil, NewError(http.StatusUnprocessableEntity, "invalid_processing_folder", err.Error())
			}
		}
		plan, err := d.Processing.PlanFolder(ctx, in.Body.Path, in.Body.Profile)
		if err != nil {
			return nil, fromProcessingError(err)
		}
		result := ProcessingFolderPlan{VaultUID: plan.VaultUID, Path: plan.Path, NodeID: plan.NodeID,
			Profile: plan.Profile, ProfileFingerprint: plan.ProfileFingerprint,
			EligibleMediaTypes: plan.EligibleMediaTypes, RetainedClasses: plan.RetainedClasses,
			ConsentState: plan.ConsentState, PendingDocuments: plan.PendingDocuments, UninspectedDocuments: plan.UninspectedDocuments,
			Flow: make([]ProcessingFlowHop, len(plan.Flow)), Stages: make([]ProcessingFolderStage, len(plan.Stages))}
		for index, hop := range plan.Flow {
			result.Flow[index] = fromProcessingFlowHop(hop)
		}
		for index, stage := range plan.Stages {
			result.Stages[index] = ProcessingFolderStage{Name: stage.Name, Pending: stage.Pending,
				Blocked: stage.Blocked, Failed: stage.Failed, Completed: stage.Completed}
		}
		for _, folder := range d.Cfg.ProcessingFolders {
			if folder.Profile == in.Body.Profile {
				result.RoutedFolders = append(result.RoutedFolders, folder.Path)
			}
		}
		sort.Strings(result.RoutedFolders)
		return &output{Body: result}, nil
	})
}
