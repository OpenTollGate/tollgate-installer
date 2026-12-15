package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// These offline fixtures distinguish an answered API query without a digest
// from an unavailable cross-check. Neither supplies independent proof, so both
// must fail acceptance. They do not establish the HTTP cause of the historical
// live failure; rate limiting is one simulated case, not a proven diagnosis.

const fixtureDigest = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

// releaseFixture serves a GitHub-shaped release: a SHA256SUMS manifest on the
// download path, and an API endpoint whose behaviour the caller chooses.
func releaseFixture(t *testing.T, apiHandler http.HandlerFunc) (assetURL string, restore func()) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/"+sha256SumsAssetName):
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(fixtureDigest + "  asset.ipk\n"))
		case strings.Contains(r.URL.Path, "/releases/tags/"):
			apiHandler(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	oldBase, oldHosts := githubAPIBase, githubReleaseHosts
	host := srv.URL[len("http://"):]
	// isGitHubReleaseHost strips the PORT before comparing, so the allowed
	// list must carry the bare host. Registering "127.0.0.1:PORT" here silently
	// disables the API lookup: releaseAssetRef returns ok=false, the API is
	// never queried, and the fixture measures nothing (found by the first
	// version of these tests failing with Independent=false for an API that
	// agreed).
	if i := strings.LastIndex(host, ":"); i >= 0 {
		host = host[:i]
	}
	githubAPIBase, githubReleaseHosts = srv.URL, []string{host}
	return srv.URL + "/O/R/releases/download/v1.0.0/asset.ipk", func() {
		githubAPIBase, githubReleaseHosts = oldBase, oldHosts
		srv.Close()
	}
}

func apiAgreeing(digest string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"assets":[{"name":"asset.ipk","digest":"sha256:` + digest + `"}]}`))
	}
}

func TestDigestIsIndependentWhenTheApiAgrees(t *testing.T) {
	assetURL, restore := releaseFixture(t, apiAgreeing(fixtureDigest))
	defer restore()

	pd := publishedDigestForAsset(assetURL, func(string) string { return "" })
	if !pd.Independent {
		t.Fatalf("API agrees with the manifest but Independent=false: %+v", pd)
	}
	if pd.Digest != fixtureDigest {
		t.Fatalf("Digest = %q, want %q", pd.Digest, fixtureDigest)
	}
}

// The defect: a rate-limited API produced a verdict indistinguishable from a
// release that publishes only same-origin data.
func TestRateLimitedApiIsReportedAsUnverifiedNotAsAFeedDefect(t *testing.T) {
	assetURL, restore := releaseFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"message":"API rate limit exceeded for 1.2.3.4"}`))
	})
	defer restore()

	pd := publishedDigestForAsset(assetURL, func(string) string { return "" })
	if pd.Independent {
		t.Fatalf("a rate-limited API cannot carry an independent verdict: %+v", pd)
	}
	if pd.Digest != fixtureDigest {
		t.Fatalf("the manifest digest must still be used: %+v", pd)
	}
	if pd.Conflict {
		t.Fatalf("a rate limit is not an anchor conflict: %+v", pd)
	}
	if !strings.Contains(pd.Source, "cross-check NOT RUN") {
		t.Fatalf("Source must name the UNRUN cross-check so a caller does not read this as a feed defect; got %q", pd.Source)
	}
	if !strings.Contains(pd.Source, "TOLLGATE_GITHUB_TOKEN") {
		t.Fatalf("Source must name the remedy; got %q", pd.Source)
	}
}

// The genuinely bad case still reads as a policy failure: the API answered and
// publishes no digest for the asset.
func TestApiAnsweringWithoutADigestIsStillSameOrigin(t *testing.T) {
	assetURL, restore := releaseFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"assets":[{"name":"asset.ipk"}]}`))
	})
	defer restore()

	pd := publishedDigestForAsset(assetURL, func(string) string { return "" })
	if pd.Independent {
		t.Fatalf("no second-origin digest exists, so Independent must be false: %+v", pd)
	}
	if strings.Contains(pd.Source, "cross-check NOT RUN") {
		t.Fatalf("the API answered — this is a feed fact, not an environment gap: %q", pd.Source)
	}
}

// A disagreement is unchanged by this work and must stay fatal.
func TestDisagreeingApiIsStillAnAnchorConflict(t *testing.T) {
	other := strings.Repeat("9", 64)
	assetURL, restore := releaseFixture(t, apiAgreeing(other))
	defer restore()

	pd := publishedDigestForAsset(assetURL, func(string) string { return "" })
	if !pd.Conflict {
		t.Fatalf("two origins disagreeing must be a conflict: %+v", pd)
	}
	if pd.Digest != "" {
		t.Fatalf("a conflict must not carry a digest a caller could trust: %+v", pd)
	}
}

// The escape hatch keeps its documented meaning: with the cross-check off the
// API is not consulted at all.
func TestCrosscheckDisabledSkipsTheApiEntirely(t *testing.T) {
	called := false
	assetURL, restore := releaseFixture(t, func(w http.ResponseWriter, r *http.Request) {
		called = true
		apiAgreeing(fixtureDigest)(w, r)
	})
	defer restore()

	pd := publishedDigestForAsset(assetURL, func(k string) string {
		if k == digestCrosscheckEnv {
			return "0"
		}
		return ""
	})
	if called {
		t.Fatal("with " + digestCrosscheckEnv + "=0 the API must not be queried")
	}
	if pd.Independent {
		t.Fatalf("cross-check disabled cannot yield an independent verdict: %+v", pd)
	}
	if pd.Digest != fixtureDigest {
		t.Fatalf("the manifest digest must still be used: %+v", pd)
	}
}
