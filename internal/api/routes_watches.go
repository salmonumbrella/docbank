package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/docbank/internal/config"
	"go.kenn.io/docbank/internal/store"
)

func registerWatchRoutes(api huma.API, d Deps) {
	registerWaitWatchedSource(api, d)
	type output struct {
		Body WatchedInboxList
	}
	huma.Register(api, huma.Operation{
		OperationID: "listWatchedInboxes", Method: http.MethodGet, Path: "/api/v1/watches",
		Summary: "List effective watched-inbox configuration and runner status",
	}, func(ctx context.Context, _ *struct{}) (*output, error) {
		watches := slices.Clone(d.Cfg.Watches)
		slices.SortFunc(watches, func(a, b config.WatchConfig) int {
			return cmp.Compare(a.Name, b.Name)
		})
		jobsByName := make(map[string]Job)
		if d.Jobs != nil {
			for _, snapshot := range d.Jobs.Snapshot() {
				jobsByName[snapshot.Name] = observableJob(snapshot)
			}
		}
		out := &output{Body: WatchedInboxList{Items: make([]WatchedInbox, 0, len(watches))}}
		for _, watch := range watches {
			item := WatchedInbox{
				Tags:     append([]string{}, watch.Tags...),
				TagError: watchTagError(ctx, d, watch.Tags),
				Name:     watch.Name, Source: watch.Source, Destination: watch.Destination,
				CaptureOnChange: watch.CaptureOnChange,
				SettleTime:      watch.SettleTime.Std().String(),
				MinimumAge:      watch.MinimumAge.Std().String(),
				ScanInterval:    watch.ScanInterval.Std().String(),
				Exclude:         append([]string{}, watch.Exclude...),
				ExcludePatterns: append([]string{}, watch.EffectiveExcludePatterns()...),
			}
			item.Processing = watchProcessingStatus(ctx, d, watch.Profile)
			item.ProcessingRoutes = watchProcessingRoutes(ctx, d, watch.Profiles)
			if job, ok := jobsByName["watch:"+watch.Name]; ok {
				item.Job = &job
			}
			out.Body.Items = append(out.Body.Items, item)
		}
		return out, nil
	})
}

func watchProcessingStatus(ctx context.Context, d Deps, profile string) *WatchProcessingStatus {
	if profile == "" {
		return nil
	}
	status := &WatchProcessingStatus{Profile: profile}
	if d.Processing == nil {
		status.Error = "Processing status unavailable"
		return status
	}
	state, err := d.Processing.RenditionConsentState(ctx, profile)
	if err != nil {
		status.Error = "Consent status unavailable; inspect with the Docbank CLI for details"
	} else {
		status.ConsentState = state
	}
	return status
}

func watchTagError(ctx context.Context, d Deps, tags []string) string {
	for _, name := range tags {
		if d.Store == nil {
			return "Tag status unavailable"
		}
		if _, err := d.Store.ResolveWatchTag(ctx, name); err != nil {
			if tagErr, ok := errors.AsType[*store.TagResolutionError](err); ok {
				return tagErr.Error()
			}
			return "Tag status unavailable"
		}
	}
	return ""
}

func watchProcessingRoutes(ctx context.Context, d Deps, profiles map[string]string) []WatchProcessingStatus {
	var routes []WatchProcessingStatus
	for family, profile := range profiles {
		status := watchProcessingStatus(ctx, d, profile)
		status.MediaFamily = family
		routes = append(routes, *status)
	}
	slices.SortFunc(routes, func(a, b WatchProcessingStatus) int { return cmp.Compare(a.MediaFamily, b.MediaFamily) })
	return routes
}

func registerWaitWatchedSource(api huma.API, d Deps) {
	type input struct {
		Name           string `path:"name"`
		SourceRef      string `query:"source_ref" required:"true"`
		SHA256         string `query:"sha256" required:"true" pattern:"^[0-9a-f]{64}$"`
		TimeoutSeconds int    `query:"timeout_seconds" default:"30" minimum:"0" maximum:"50"`
	}
	type output struct{ Body WatchedSourceWait }
	huma.Register(api, huma.Operation{
		OperationID: "waitWatchedSource", Method: http.MethodGet, Path: "/api/v1/watches/{name}/sources/wait",
		Summary:     "Wait for watched bytes and report lexical readiness",
		Description: "Returns a retained same-node version with the accepted bytes; it does not identify a particular write event.",
	}, func(ctx context.Context, in *input) (*output, error) {
		if !slices.ContainsFunc(d.Cfg.Watches, func(w config.WatchConfig) bool { return w.Name == in.Name }) {
			return nil, NewError(http.StatusNotFound, "watch_not_found", "watch not found")
		}
		ref := in.SourceRef
		if !utf8.ValidString(ref) || ref == "" || ref == "." || path.IsAbs(ref) || ref == ".." || strings.HasPrefix(ref, "../") || path.Clean(ref) != ref || strings.Contains(ref, "\\") {
			return nil, NewError(http.StatusUnprocessableEntity, "validation", "source_ref must be a canonical relative slash path")
		}
		timeout := in.TimeoutSeconds
		start := time.Now()
		deadline := start.Add(time.Duration(timeout) * time.Second)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		var firstHash string
		initialAbsence := ""
		first := true
		changed := false
		for {
			snapshot, err := d.Store.WatchedSourceAcceptance(ctx, in.Name, ref, in.SHA256)
			if err != nil {
				return nil, FromStoreError(err)
			}
			result := WatchedSourceWait{Watch: in.Name, SourceRef: ref, ExpectedSHA256: in.SHA256, Recorded: snapshot.Recorded, AcceptedSHA256: snapshot.AcceptedSHA256, AbsentSince: snapshot.AbsentSince}
			if first {
				firstHash = snapshot.AcceptedSHA256
				initialAbsence = snapshot.AbsentSince
				first = false
			} else if snapshot.AcceptedSHA256 != firstHash {
				changed = true
			}
			absentAt, _ := time.Parse(time.RFC3339, snapshot.AbsentSince)
			if snapshot.Node.TrashedAt != nil || (!absentAt.IsZero() && (snapshot.AbsentSince != initialAbsence || !absentAt.Before(start))) {
				result.Outcome = "source_missing"
				return &output{Body: result}, nil
			}
			if snapshot.Version != nil {
				result.Outcome = "accepted"
				result.NodeID = snapshot.Node.ID
				result.ContentVersionID = snapshot.Version.ID
				result.SHA256 = snapshot.Version.BlobHash
				result.Size = snapshot.Version.Size
				result.IsCurrent = snapshot.Node.CurrentVersionID == snapshot.Version.ID
				lexical := "not_current"
				if result.IsCurrent {
					coverage, err := searchTextCoverage(ctx, d, store.SearchOptions{ContentVersionIDs: []string{snapshot.Version.ID}})
					if err != nil {
						return nil, err
					}
					lexical = "ready"
					if coverage.Pending > 0 {
						lexical = "pending"
					} else if coverage.NoText > 0 {
						lexical = "no_text"
					}
				}
				result.Indexing = &WatchedSourceIndexing{Lexical: lexical}
				return &output{Body: result}, nil
			}
			if !time.Now().Before(deadline) {
				result.Outcome = "timeout"
				if snapshot.AbsentSince != "" {
					result.Outcome = "source_missing"
				} else if changed && snapshot.AcceptedSHA256 != in.SHA256 {
					result.Outcome = "source_changed"
				}
				return &output{Body: result}, nil
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-ticker.C:
			}
		}
	})
}
