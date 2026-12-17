package rerankeval_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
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
	var fixture struct {
		Queries []struct {
			ID     string `json:"id"`
			Target string `json:"target_sentence"`
		} `json:"queries"`
	}
	data, err := os.ReadFile(filepath.Join("testdata", "chunk-corpus.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &fixture))
	targets := make(map[string]string)
	for _, q := range fixture.Queries {
		targets[q.ID] = q.Target
	}
	evidencePolicy, err := document.NewEvidencePolicy(4096)
	require.NoError(t, err)
	local := cfg.EmbeddingProfiles[config.LocalTextProfile]
	require.Equal(t, "chunk/v1", local.Chunk.Formatter)
	require.Equal(t, 128, local.Chunk.OverlapTokens)
	require.Equal(t, 1024, local.Chunk.MaxTokens)
	require.Equal(t, 1024, local.MaxInputTokens)
	runner := &chunkRunner{client: client, vectors: make(map[string]map[string][]float32)}
	if client != nil {
		d := client.Descriptor()
		runner.authorization = document.EmbeddingAuthorization{
			ProviderID: d.ID, DescriptorFingerprint: d.Fingerprint, PolicyFingerprint: d.PolicyFingerprint,
			MaxBatchItems: 1, MaxInputBytes: local.MaxInputBytes, MaxResponseBytes: local.MaxResponseBytes,
		}
	}

	var systems []embeddingeval.System
	corpora := make(map[string]embeddingeval.Corpus)
	split := make(map[string]bool)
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
		policy, err := document.NewInputPolicy(binding, document.UnicodeRuneTokenizer{}, fingerprints.EvidenceLexical, nil)
		require.NoError(t, err)
		runner.contract = policy.ModelInput
		systems = append(systems, embeddingeval.System{ID: formatter, RecipeFingerprint: fingerprints.EmbeddingInput[binding.Name]})
		rows := make(map[string][]float32)
		passages := embeddingeval.Corpus{ID: corpus.ID, Version: corpus.Version}
		for _, q := range corpus.Queries {
			passages.Queries = append(passages.Queries, embeddingeval.Query{ID: q.ID, Text: q.Text})
		}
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
			for qi, q := range corpus.Queries {
				if q.Judgments[0].DocumentID != doc.ID {
					continue
				}
				target := targets[q.ID]
				require.NotEmpty(t, target)
				byteStart := strings.Index(doc.Text, target)
				require.GreaterOrEqual(t, byteStart, 0)
				require.Equal(t, byteStart, strings.LastIndex(doc.Text, target), "target must be unique")
				start := utf8.RuneCountInString(doc.Text[:byteStart])
				finish := start + utf8.RuneCountInString(target)
				runes := []rune(doc.Text)
				for i, generated := range generation.Inputs {
					span := generated.SourceSpan
					lo, hi := max(start, span.CharStart), min(finish, span.CharEnd)
					if lo >= hi || strings.TrimSpace(string(runes[lo:hi])) == "" {
						continue
					}
					id := fmt.Sprintf("%s#%d", doc.ID, i)
					passages.Queries[qi].Judgments = append(passages.Queries[qi].Judgments, embeddingeval.Judgment{DocumentID: id, Grade: 1})
					if lo > start || hi < finish {
						split[q.ID] = true
					}
				}
			}
			for i, input := range inputs {
				rendered := policy.ModelInput.EncodeDocument(input.Text)
				require.Equal(t, generation.Inputs[i].Rendered, rendered)
				require.Equal(t, utf8.RuneCountInString(rendered), generation.Inputs[i].RenderedTokens)
				require.LessOrEqual(t, generation.Inputs[i].RenderedTokens, policy.MaxInputTokens)
				vector, err := runner.embed(t.Context(), input)
				require.NoError(t, err)
				id := fmt.Sprintf("%s#%d", doc.ID, i)
				rows[id] = vector
				passages.Documents = append(passages.Documents, embeddingeval.Document{ID: id, Text: input.Text})
			}
			renderedTokens += generation.TotalRenderedTokens
		}
		corpora[formatter] = passages
		t.Logf("%s indexing total = %d rendered unicode-runes including document prefixes", formatter, renderedTokens)
	}
	require.NotEqual(t, systems[0].RecipeFingerprint, systems[1].RecipeFingerprint)
	for _, q := range corpus.Queries {
		if strings.HasPrefix(q.ID, "cut-") {
			require.True(t, split[q.ID], "cut control must be split by a policy: %s", q.ID)
		}
		if strings.HasPrefix(q.ID, "whole-") {
			require.False(t, split[q.ID], "whole control must stay whole: %s", q.ID)
		}
	}
	for _, system := range systems {
		for _, group := range []string{"cut-", "whole-"} {
			subset := corpora[system.ID]
			subset.Queries = nil
			for _, query := range corpora[system.ID].Queries {
				if strings.HasPrefix(query.ID, group) {
					require.NotEmpty(t, query.Judgments, "target must overlap a passage: %s", query.ID)
					subset.Queries = append(subset.Queries, query)
				}
			}
			report, err := embeddingeval.Evaluate(t.Context(), subset, []embeddingeval.System{system}, 1, runner)
			require.NoError(t, err)
			result := report.Systems[0]
			require.Len(t, result.Trials[0].Queries, len(subset.Queries))
			t.Logf("%s %s %s queries=%d passage hit@1=%.3f MRR=%.3f", corpus.ID, system.ID,
				strings.TrimSuffix(group, "-"), len(subset.Queries), result.Aggregate.HitAt1.Mean, result.Aggregate.MRR.Mean)
		}
	}
}

type chunkRunner struct {
	client        *openaicompat.Client
	authorization document.EmbeddingAuthorization
	contract      document.ModelInputContract
	vectors       map[string]map[string][]float32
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
	for id, chunk := range r.vectors[system.ID] {
		neighbors = append(neighbors, vectorindex.Neighbor{InputKey: id, Score: vectorindex.Cosine(vector, chunk)})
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
