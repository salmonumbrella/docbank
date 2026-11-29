package daemonconn

import (
	"context"
	"errors"

	"go.kenn.io/docbank/internal/api"
	"go.kenn.io/docbank/internal/apiclient"
)

// WaitWatchedSource returns a validated receipt for a watched source.
func (c *Connection) WaitWatchedSource(ctx context.Context, watch, ref, hash string, timeoutSeconds int64) (api.WatchedSourceWait, error) {
	if timeoutSeconds < 0 || timeoutSeconds > 50 || !validSHA256Hex(hash) {
		return api.WatchedSourceWait{}, errors.New("invalid watch wait input")
	}
	result, err := c.API().WaitWatchedSource(ctx, &apiclient.WaitWatchedSourceRequestOptions{
		PathParams: &apiclient.WaitWatchedSourcePath{Name: watch},
		Query:      &apiclient.WaitWatchedSourceQuery{SourceRef: ref, Sha256: hash, TimeoutSeconds: &timeoutSeconds},
	})
	if err != nil {
		return api.WatchedSourceWait{}, err
	}
	if result.Watch != watch || result.SourceRef != ref || result.ExpectedSHA256 != hash {
		return api.WatchedSourceWait{}, errors.New("daemon returned mismatched watch wait receipt")
	}
	switch result.Outcome {
	case "accepted":
		if !result.Recorded || result.AcceptedSHA256 != hash || result.SHA256 != hash || result.NodeID <= 0 || !validUUIDv4(result.ContentVersionID) || result.Size < 0 || result.Indexing == nil {
			return api.WatchedSourceWait{}, errors.New("daemon returned invalid watch acceptance")
		}
		switch result.Indexing.Lexical {
		case "pending", "ready", "no_text", "not_current":
		default:
			return api.WatchedSourceWait{}, errors.New("daemon returned invalid lexical readiness")
		}
	case "source_changed", "source_missing", "timeout":
	default:
		return api.WatchedSourceWait{}, errors.New("daemon returned invalid watch wait outcome")
	}
	return *result, nil
}
