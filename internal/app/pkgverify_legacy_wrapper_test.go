package app

import (
	"net/http"
	"testing"
)

func TestGithubReleaseAssetDigestContract(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"valid digest", `{"assets":[{"name":"asset.ipk","digest":"sha256:` + fixtureDigest + `"}]}`, fixtureDigest},
		{"absent asset", `{"assets":[{"name":"other.ipk","digest":"sha256:` + fixtureDigest + `"}]}`, ""},
		{"empty digest", `{"assets":[{"name":"asset.ipk","digest":""}]}`, ""},
		{"malformed JSON", `{"assets":`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assetURL, restore := releaseFixture(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			})
			defer restore()
			digest, ok := githubReleaseAssetDigest(assetURL, "asset.ipk")
			if digest != tc.want || ok != (tc.want != "") {
				t.Fatalf("githubReleaseAssetDigest = (%q, %t), want (%q, %t)", digest, ok, tc.want, tc.want != "")
			}
		})
	}
}

func TestGithubReleaseAssetDigestReturnsFalseOnForbidden(t *testing.T) {
	assetURL, restore := releaseFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})
	defer restore()

	digest, ok := githubReleaseAssetDigest(assetURL, "asset.ipk")
	if digest != "" || ok {
		t.Fatalf("githubReleaseAssetDigest on HTTP 403 = (%q, %t), want (\"\", false)", digest, ok)
	}
}
