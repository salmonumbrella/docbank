package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMemoryBrowser(t *testing.T) {
	t.Parallel()
	const (
		root        = "/api/v1/memory/"
		collections = root + "collections"
		id          = "93a12748-f249-4c36-8ce6-4c6631abf242"
		hold        = "11111111-1111-4111-8111-111111111111"
		sources     = collections + "/" + id + "/sources"
		holds       = collections + "/" + id + "/holds"
		release     = holds + "/" + hold + "/release"
	)
	allowed := func(method, target string) bool {
		return webSessionRequestAllowed(httptest.NewRequestWithContext(t.Context(), method, target, nil))
	}
	for _, target := range []string{
		collections, sources, sources + "?q=restore+drill&limit=20&cursor=abc.def",
		sources + "?limit=100", holds, holds + "?limit=100&after=" + hold, holds + "?limit=250",
	} {
		assert.True(t, allowed(http.MethodGet, target), target)
		assert.False(t, allowed(http.MethodHead, target), target)
		assert.False(t, allowed(http.MethodDelete, target), target)
		if target != holds {
			assert.False(t, allowed(http.MethodPost, target), target)
		}
	}
	for _, target := range []string{root + "read", root + "outline", root + "history", root + "okf", holds, release} {
		assert.True(t, allowed(http.MethodPost, target), target)
		assert.False(t, allowed(http.MethodPost, target+"?q=x"), target)
		assert.False(t, allowed(http.MethodPut, target), target)
		if target != holds {
			assert.False(t, allowed(http.MethodGet, target), target)
		}
	}
	for _, target := range []string{
		root + "watches/notes/preview", root + "watches/notes/wait", root + "watches/notes/enroll",
		root + "archive/collections/" + id + "/holds", root + "archive/collections/" + id + "/holds/" + hold + "/release",
		collections + "?limit=1", collections + "/bad/sources", collections + "/bad/holds",
		collections + "/" + id + "%2Fsources", holds + "/bad/release", holds + "/" + hold + "/release/extra",
		sources + "?q=x&%71=y", sources + "?q=%20", sources + "?q=%zz", sources + "?after=" + id,
		sources + "?cursor=a&cursor=b", sources + "?cursor=", sources + "?limit=101",
		holds + "?after=bad", holds + "?after=" + hold + "&after=" + hold, holds + "?limit=251",
		holds + "?q=x", holds + "?cursor=x", holds + "?after=",
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			assert.False(t, allowed(method, target), "%s %s", method, target)
		}
	}
	for _, target := range []string{holds, sources} {
		for _, query := range []string{"limit=0", "limit=-1", "limit=1.5", "limit=", "limit=1&limit=2", "unknown=x"} {
			assert.False(t, allowed(http.MethodGet, target+"?"+query), "%s?%s", target, query)
		}
	}
}
