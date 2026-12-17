package rerankeval_test

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document"
	embeddingeval "go.kenn.io/docbank/document/embedding/eval"
	"go.kenn.io/docbank/document/openaicompat"
	"go.kenn.io/docbank/internal/config"
	"go.kenn.io/docbank/internal/vectorindex"
)

func TestSyntheticChunkPolicyComparison(t *testing.T) {
	cfg, err := config.Default().WithLocalText("nomic-embed-text")
	require.NoError(t, err)
	t.Log(syntheticComparisonCaveat)
	compareChunkPolicies(t, cfg, nil)
}

func TestLiveChunkPolicyComparison(t *testing.T) {
	if os.Getenv("CHUNK_EVAL_LIVE") != "1" {
		t.Skip("set CHUNK_EVAL_LIVE=1 and CHUNK_EVAL_ORIGIN for a local Nomic embeddings service")
	}
	origin := os.Getenv("CHUNK_EVAL_ORIGIN")
	endpoint, err := url.Parse(origin)
	require.NoError(t, err)
	addr, err := netip.ParseAddr(endpoint.Hostname())
	require.NoError(t, err)
	require.True(t, addr.IsLoopback())
	cfg, err := config.Default().WithLocalText("nomic-embed-text")
	require.NoError(t, err)
	profile, err := config.ManagedEmbeddingProfile(cfg.EmbeddingProfiles[config.LocalTextProfile],
		func(context.Context) (string, error) { return origin, nil })
	require.NoError(t, err)
	client, err := openaicompat.New(profile, nil, http.DefaultClient)
	require.NoError(t, err)
	compareChunkPolicies(t, cfg, client)
}

func compareChunkPolicies(t *testing.T, cfg config.Config, client *openaicompat.Client) {
	t.Helper()
	corpus := loadComparisonCorpus(t, "chunk-corpus.json")
	evidencePolicy, err := document.NewEvidencePolicy(4096)
	require.NoError(t, err)
	local := cfg.EmbeddingProfiles[config.LocalTextProfile]
	require.Equal(t, "chunk/v1", local.Chunk.Formatter)
	require.Equal(t, 128, local.Chunk.OverlapTokens)
	require.Equal(t, 1024, local.Chunk.MaxTokens)
	require.Equal(t, 1024, local.MaxInputTokens)
	runner := &chunkRunner{client: client, vectors: make(map[string]map[string][][]float32)}
	if client != nil {
		d := client.Descriptor()
		runner.authorization = document.EmbeddingAuthorization{
			ProviderID: d.ID, DescriptorFingerprint: d.Fingerprint, PolicyFingerprint: d.PolicyFingerprint,
			MaxBatchItems: 1, MaxInputBytes: local.MaxInputBytes, MaxResponseBytes: local.MaxResponseBytes,
		}
	}

	var systems []embeddingeval.System
	for _, formatter := range []string{local.Chunk.Formatter, document.SentenceContextFormatter} {
		if formatter == document.SentenceContextFormatter {
			local.Chunk.Formatter, local.Chunk.OverlapTokens = formatter, 0
			cfg.EmbeddingProfiles[config.LocalTextProfile] = local
		}
		resolved, err := cfg.ProcessingProfile(config.LocalTextProfile)
		require.NoError(t, err)
		_, fingerprints, err := document.CanonicalProfile(resolved.Document)
		require.NoError(t, err)
		binding := resolved.Document.Embeddings[0]
		policy, err := document.NewInputPolicy(binding, evalRuneTokenizer{}, fingerprints.EvidenceLexical, nil)
		require.NoError(t, err)
		runner.contract = policy.ModelInput
		systems = append(systems, embeddingeval.System{ID: formatter, RecipeFingerprint: fingerprints.EmbeddingInput[binding.Name]})
		rows := make(map[string][][]float32)
		runner.vectors[formatter] = rows
		var renderedTokens int64
		for _, doc := range corpus.Documents {
			evidence, _, err := document.BuildSuppliedTextEvidenceV1(document.SuppliedText{Provider: "synthetic", Text: doc.Text}, evidencePolicy)
			require.NoError(t, err)
			generation, err := document.BuildEmbeddingInputs(evidence, policy, document.GenerationLimits{
				MaxInputs: 8, MaxTotalContentTokens: 8192, MaxTotalRenderedTokens: 8192,
				MaxTotalContentBytes: 1 << 20, MaxTotalRenderedBytes: 1 << 20,
				MaxFittingWorkTokens: 1 << 20, MaxFittingWorkBytes: 1 << 20,
			})
			require.NoError(t, err)
			require.NoError(t, generation.ValidateEvidence(evidence))
			inputs, err := generation.ToEmbeddingInputs(policy.ModelInput)
			require.NoError(t, err)
			require.Len(t, inputs, 2)
			// Both policies start passage two at rune 879. The baseline
			// also cuts a different sentence at the end of its overlap.
			require.Equal(t, 879, generation.Inputs[1].SourceSpan.CharStart)
			if formatter == document.SentenceContextFormatter {
				require.NotEmpty(t, generation.Inputs[0].ContextAfter)
				require.NotEmpty(t, generation.Inputs[1].ContextBefore)
			} else {
				require.Equal(t, 1007, generation.Inputs[0].SourceSpan.CharEnd)
			}
			for i, input := range inputs {
				rendered := policy.ModelInput.EncodeDocument(input.Text)
				require.Equal(t, generation.Inputs[i].Rendered, rendered)
				require.Equal(t, utf8.RuneCountInString(rendered), generation.Inputs[i].RenderedTokens)
				require.LessOrEqual(t, generation.Inputs[i].RenderedTokens, policy.MaxInputTokens)
				vector, err := runner.embed(t.Context(), input)
				require.NoError(t, err)
				rows[doc.ID] = append(rows[doc.ID], vector)
			}
			renderedTokens += generation.TotalRenderedTokens
		}
		t.Logf("%s indexing total = %d rendered unicode-runes including document prefixes", formatter, renderedTokens)
	}
	require.NotEqual(t, systems[0].RecipeFingerprint, systems[1].RecipeFingerprint)
	for _, group := range []string{"cut-", "whole-"} {
		subset := corpus
		subset.Queries = nil
		for _, query := range corpus.Queries {
			if strings.HasPrefix(query.ID, group) {
				subset.Queries = append(subset.Queries, query)
			}
		}
		report, err := embeddingeval.Evaluate(t.Context(), subset, systems, 1, runner)
		require.NoError(t, err)
		require.Len(t, report.Systems, 2)
		for _, system := range report.Systems {
			require.Len(t, system.Trials[0].Queries, len(subset.Queries))
			t.Logf("%s %s %s queries=%d document hit@1=%.3f MRR=%.3f", corpus.ID, system.System.ID,
				strings.TrimSuffix(group, "-"), len(subset.Queries), system.Aggregate.HitAt1.Mean, system.Aggregate.MRR.Mean)
		}
	}
}

type chunkRunner struct {
	client        *openaicompat.Client
	authorization document.EmbeddingAuthorization
	contract      document.ModelInputContract
	vectors       map[string]map[string][][]float32
}

func (r *chunkRunner) embed(ctx context.Context, input document.EmbeddingInput) ([]float32, error) {
	if r.client != nil {
		result, err := r.client.Embed(ctx, []document.EmbeddingInput{input}, r.authorization)
		if err != nil {
			return nil, err
		}
		return result.Vectors[0].Values, nil
	}
	encode := r.contract.EncodeDocument
	if input.Role == document.EmbeddingRoleQuery {
		encode = r.contract.EncodeQuery
	}
	vector := make([]float32, 256)
	for _, word := range strings.FieldsFunc(strings.ToLower(encode(input.Text)), func(r rune) bool { return !unicode.IsLetter(r) }) {
		hash := sha256.Sum256([]byte(word))
		vector[hash[0]]++
	}
	return vector, nil
}

func (r *chunkRunner) Search(ctx context.Context, system embeddingeval.System, _ embeddingeval.Corpus, query embeddingeval.Query) (embeddingeval.SearchResult, error) {
	vector, err := r.embed(ctx, document.EmbeddingInput{Key: query.ID, Role: document.EmbeddingRoleQuery, Kind: document.EmbeddingInputQueryText, Text: query.Text})
	if err != nil {
		return embeddingeval.SearchResult{}, err
	}
	var neighbors []vectorindex.Neighbor
	for id, chunks := range r.vectors[system.ID] {
		best := -1.0
		for _, chunk := range chunks {
			best = max(best, vectorindex.Cosine(vector, chunk))
		}
		neighbors = append(neighbors, vectorindex.Neighbor{InputKey: id, Score: best})
	}
	vectorindex.SortNeighbors(document.VectorMetricCosine, neighbors)
	var result embeddingeval.SearchResult
	for _, neighbor := range neighbors {
		result.DocumentIDs = append(result.DocumentIDs, neighbor.InputKey)
	}
	if r.client != nil {
		result.Usage.ProviderCalls = 1
	}
	return result, nil
}

// The daemon's unicode-runes tokenizer lives in package main.
type evalRuneTokenizer struct{}

func (evalRuneTokenizer) Identity() document.TokenizerIdentity {
	return document.TokenizerIdentity{Name: "unicode-runes", Revision: "v1"}
}

func (evalRuneTokenizer) PrefixTokenCountsMonotonic() bool { return true }

func (evalRuneTokenizer) Tokenize(text string, limit int) ([]document.TokenBoundary, error) {
	n := utf8.RuneCountInString(text)
	if n > limit {
		return nil, document.ErrTokenizerLimit
	}
	tokens := make([]document.TokenBoundary, n)
	for i := range tokens {
		tokens[i] = document.TokenBoundary{Start: i, End: i + 1}
	}
	return tokens, nil
}
