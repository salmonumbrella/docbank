package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/docbank/document"
	"go.kenn.io/docbank/internal/config"
)

// Frozen before inference: two phrasings and variants per class, three absent
// queries, two hard negatives; floor = ceil((max nonmatch + .01)*1000)/1000,
// accepted only if every best match exceeds max nonmatch by at least .03.
var photoCalibration = []struct {
	name    string
	queries [2]string
	col     color.RGBA
}{
	{"apple", [2]string{"a red apple with a green leaf", "a red apple fruit"}, color.RGBA{220, 30, 30, 255}},
	{"car", [2]string{"a blue car with black wheels", "a blue automobile"}, color.RGBA{30, 80, 220, 255}},
	{"tree", [2]string{"a green tree with a brown trunk", "a leafy green tree"}, color.RGBA{30, 160, 50, 255}},
	{"sun", [2]string{"a yellow sun with rays", "a bright yellow sun"}, color.RGBA{240, 200, 20, 255}},
	{"circle", [2]string{"a purple circle", "a round purple shape"}, color.RGBA{145, 40, 180, 255}},
	{"square", [2]string{"an orange square", "an orange square shape"}, color.RGBA{240, 120, 20, 255}},
}
var photoHoldout = []struct {
	name    string
	queries [2]string
	col     color.RGBA
}{
	{"cross", [2]string{"a black cross", "a black plus sign"}, color.RGBA{15, 15, 15, 255}},
	{"triangle", [2]string{"a blue triangle", "a blue triangular shape"}, color.RGBA{30, 80, 220, 255}},
	{"heart", [2]string{"a red heart", "a red heart shape"}, color.RGBA{220, 30, 30, 255}},
	{"house", [2]string{"a gray house", "a small gray house"}, color.RGBA{100, 100, 100, 255}},
	{"diamond", [2]string{"a green diamond", "a green diamond shape"}, color.RGBA{30, 160, 50, 255}},
	{"star", [2]string{"a purple star", "a purple star shape"}, color.RGBA{145, 40, 180, 255}},
}
var photoHoldoutAbsent = []string{"a white airplane", "a brown horse", "a pink flower"}
var photoAbsent = []string{"a black bicycle", "a pink elephant", "a brown dog"}

func photoDrawing(index, variant int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 256, 256))
	rng := rand.New(rand.NewPCG(123, uint64(variant+1))) //nolint:gosec // Frozen deterministic synthetic calibration fixture, not security randomness.
	for y := range 256 {
		for x := range 256 {
			bg := uint8(235 - variant*18)
			c := color.RGBA{bg, bg, bg, 255}
			if index == 7 {
				n := uint8(rng.IntN(256))
				c = color.RGBA{n, n, n, 255}
			}
			dx, dy := x-(128+variant*8), y-(128-variant*7)
			r := 63 - variant*8
			if index < 6 {
				inside := false
				switch index {
				case 0, 4:
					inside = dx*dx+dy*dy < r*r
				case 1:
					inside = (dx > -80 && dx < 80 && dy > -5 && dy < 40) || (dx > -48 && dx < 40 && dy > -35 && dy <= -5)
				case 2:
					inside = (dx*dx+(dy+25)*(dy+25) < r*r) || (dx > -12 && dx < 12 && dy > 15 && dy < 90)
				case 3:
					inside = dx*dx+dy*dy < r*r || (absPhoto(dx) < 8 && absPhoto(dy) < 90) || (absPhoto(dy) < 8 && absPhoto(dx) < 90)
				case 5:
					inside = absPhoto(dx) < r && absPhoto(dy) < r
				}
				if inside {
					c = photoCalibration[index].col
				}
				if index == 1 && ((dx+45)*(dx+45)+(dy-42)*(dy-42) < 15*15 || (dx-45)*(dx-45)+(dy-42)*(dy-42) < 15*15) {
					c = color.RGBA{20, 20, 20, 255}
				}
				if index == 0 && dx > 0 && dx < 30 && dy < -r+10 && dy > -r-12 {
					c = color.RGBA{30, 150, 40, 255}
				}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 90}); err != nil {
		panic(err)
	}
	return out.Bytes()
}
func photoHoldoutDrawing(index, variant int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 256, 256))
	for y := range 256 {
		for x := range 256 {
			bg := uint8(235 - variant*18)
			c := color.RGBA{bg, bg, bg, 255}
			dx, dy := x-(128+variant*8), y-(128-variant*7)
			r := 65 - variant*8
			inside := false
			switch index {
			case 0:
				inside = (absPhoto(dx) < 12 && absPhoto(dy) < r) || (absPhoto(dy) < 12 && absPhoto(dx) < r)
			case 1:
				inside = dy >= -r && dy <= r && absPhoto(dx) < (dy+r)/2
			case 2:
				inside = ((dx+25)*(dx+25)+(dy+25)*(dy+25) < 35*35) || ((dx-25)*(dx-25)+(dy+25)*(dy+25) < 35*35) || (dy >= 0 && dy < 65 && absPhoto(dx) < 65-dy)
			case 3:
				inside = (absPhoto(dx) < 55 && dy > 0 && dy < 65) || (dy >= -60 && dy <= 0 && absPhoto(dx) < dy+60)
			case 4:
				inside = absPhoto(dx)+absPhoto(dy) < r
			case 5:
				inside = (absPhoto(dx) < 12 && absPhoto(dy) < r) || (absPhoto(dy) < 12 && absPhoto(dx) < r) || (absPhoto(dx-dy) < 12 && absPhoto(dx) < r/2) || (absPhoto(dx+dy) < 12 && absPhoto(dx) < r/2)
			}
			if inside {
				c = photoHoldout[index].col
			}
			img.SetRGBA(x, y, c)
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 90}); err != nil {
		panic(err)
	}
	return out.Bytes()
}
func absPhoto(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
func photoScore(a, b []float32) float64 {
	var sum float64
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}
func photoFloor(negative, minimumBest float64) (float64, bool) {
	if minimumBest-negative < .03 {
		return 0, false
	}
	return math.Ceil((negative+.01)*1000-1e-9) / 1000, true
}
func TestPhotoCalibrationRule(t *testing.T) {
	floor, ok := photoFloor(.61, .66)
	require.True(t, ok)
	require.InDelta(t, .62, floor, 1e-9)
	_, ok = photoFloor(.61, .63)
	require.False(t, ok)
}

func TestLocalPhotoCalibration(t *testing.T) {
	if os.Getenv("DOCBANK_TEST_LITERT_CALIBRATE") != "1" {
		t.Skip("requires pinned local model")
	}
	data, err := os.ReadFile("../../deploy/litert-embedding/docbank-photos.toml")
	require.NoError(t, err)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "config.toml"), data, 0600))
	t.Setenv("DOCBANK_PHOTO_LOCAL_TOKEN", "synthetic-token")
	cfg, err := config.Load(root)
	require.NoError(t, err)
	bundle, err := configureEmbeddingRuntimeBundle(cfg)
	require.NoError(t, err)
	provider := bundle.providers["images"]
	d := provider.Descriptor()
	auth := document.EmbeddingAuthorization{ProviderID: d.ID, DescriptorFingerprint: d.Fingerprint, PolicyFingerprint: d.PolicyFingerprint, MaxBatchItems: 1, MaxInputBytes: 2097152, MaxResponseBytes: 65536}
	started := time.Now()
	normMin, normMax := 2.0, 0.0
	noteNorm := func(v []float32) []float32 {
		var squared float64
		for _, x := range v {
			squared += float64(x) * float64(x)
		}
		n := math.Sqrt(squared)
		normMin = min(normMin, n)
		normMax = max(normMax, n)
		return v
	}
	embedImage := func(payload []byte) []float32 {
		hash := fmt.Sprintf("%x", sha256.Sum256(payload))
		source := &photoTestUpload{Reader: bytes.NewReader(payload), metadata: document.AuthorizedUploadMetadata{MediaFamily: "image", MediaType: "image/jpeg", ByteLength: int64(len(payload)), SHA256: hash, CapabilityRecordChecksum: strings.Repeat("a", 64), ProviderMetadataChecksum: strings.Repeat("b", 64), InputKind: document.RenditionInputDerivedUpload}}
		result, e := provider.Embed(t.Context(), []document.EmbeddingInput{{Key: "image", Role: document.EmbeddingRoleDocument, Kind: document.EmbeddingInputImage, Source: source}}, auth)
		require.NoError(t, e)
		return noteNorm(result.Vectors[0].Values)
	}
	embedQuery := func(query string) []float32 {
		result, e := provider.Embed(t.Context(), []document.EmbeddingInput{{Key: "query", Role: document.EmbeddingRoleQuery, Kind: document.EmbeddingInputQueryText, Text: query}}, auth)
		require.NoError(t, e)
		return noteNorm(result.Vectors[0].Values)
	}
	var images [][]float32
	var labels []int
	for i := range photoCalibration {
		for variant := range 2 {
			images = append(images, embedImage(photoDrawing(i, variant)))
			labels = append(labels, i)
		}
	}
	for _, i := range []int{6, 7} {
		images = append(images, embedImage(photoDrawing(i, 0)))
		labels = append(labels, -1)
	}
	negMax, minBest, negMin, matchMin, matchMax := -1.0, 1.0, 1.0, 1.0, -1.0
	for i, class := range photoCalibration {
		for _, query := range class.queries {
			v := embedQuery(query)
			best := -1.0
			for j, img := range images {
				score := photoScore(v, img)
				if labels[j] == i {
					best = max(best, score)
					matchMin = min(matchMin, score)
					matchMax = max(matchMax, score)
				} else {
					negMin = min(negMin, score)
					negMax = max(negMax, score)
				}
			}
			minBest = min(minBest, best)
		}
	}
	for _, query := range photoAbsent {
		v := embedQuery(query)
		for _, img := range images {
			score := photoScore(v, img)
			negMax = max(negMax, score)
			negMin = min(negMin, score)
		}
	}
	floor, ok := photoFloor(negMax, minBest)
	t.Logf("frozen calibration: 6 classes, 12 queries, 14 images, 3 absent queries; max nonmatch=%.6f min best match=%.6f gap=%.6f passes=%v candidate=%.3f", negMax, minBest, minBest-negMax, ok, floor)
	t.Logf("calibration runtime: %s, vector norm %.9f..%.9f", time.Since(started), normMin, normMax)
	t.Logf("calibration score ranges: relevant %.6f..%.6f nonmatch %.6f..%.6f", matchMin, matchMax, negMin, negMax)
	if !ok {
		t.Log("calibration failed; similarity floor must remain unset")
		return
	}
	// Freeze the candidate before evaluating the disjoint holdout; never retune.
	t.Logf("frozen candidate floor %.3f", floor)
	images = nil
	labels = nil
	for i := range photoHoldout {
		for variant := range 2 {
			images = append(images, embedImage(photoHoldoutDrawing(i, variant)))
			labels = append(labels, i)
		}
	}
	for _, i := range []int{6, 7} {
		images = append(images, embedImage(photoDrawing(i, 1)))
		labels = append(labels, -1)
	}
	top1, above, total, falseAccept := 0, 0, 0, 0
	var queries [][]float32
	recovered := make([]bool, 12)
	for i, class := range photoHoldout {
		for _, query := range class.queries {
			v := embedQuery(query)
			queries = append(queries, v)
			best, bestIndex := -2.0, -1
			for j, img := range images {
				score := photoScore(v, img)
				if labels[j] == i && score >= floor {
					recovered[j] = true
				}
				if score > best {
					best, bestIndex = score, j
				}
			}
			total++
			if labels[bestIndex] == i {
				top1++
			}
			if labels[bestIndex] == i && best >= floor {
				above++
			}
		}
	}
	for _, query := range photoHoldoutAbsent {
		v := embedQuery(query)
		queries = append(queries, v)
		for _, img := range images {
			if photoScore(v, img) >= floor {
				falseAccept++
			}
		}
	}
	recall := 0
	for _, found := range recovered {
		if found {
			recall++
		}
	}
	maxDrift := 0.0
	for i := range photoHoldout {
		for variant := range 2 {
			again := embedImage(photoHoldoutDrawing(i, variant))
			for _, v := range queries {
				maxDrift = max(maxDrift, math.Abs(photoScore(v, images[i*2+variant])-photoScore(v, again)))
			}
		}
	}
	for j, i := range []int{6, 7} {
		again := embedImage(photoDrawing(i, 1))
		for _, v := range queries {
			maxDrift = max(maxDrift, math.Abs(photoScore(v, images[12+j])-photoScore(v, again)))
		}
	}
	for i, class := range photoHoldout {
		for j, query := range class.queries {
			again := embedQuery(query)
			for _, img := range images {
				maxDrift = max(maxDrift, math.Abs(photoScore(queries[i*2+j], img)-photoScore(again, img)))
			}
		}
	}
	for i, query := range photoHoldoutAbsent {
		again := embedQuery(query)
		for _, img := range images {
			maxDrift = max(maxDrift, math.Abs(photoScore(queries[12+i], img)-photoScore(again, img)))
		}
	}
	t.Logf("holdout top1=%d/%d relevant-above-floor=%d/%d image recall=%d/12 absent false accepts=%d max score drift=%.6f", top1, total, above, total, recall, falseAccept, maxDrift)
	if top1 != total || above != total || falseAccept != 0 || maxDrift > 0.001 {
		t.Log("holdout failed; similarity floor must remain unset")
		return
	}
	t.Log("holdout passed; candidate is limited to these synthetic drawings")
}
