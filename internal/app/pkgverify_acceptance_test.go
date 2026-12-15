package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// This transport has no network fallback: every request is answered in memory.
// Run the actual live acceptance test in a child so Fatal/Skip become observable
// exit statuses, without adding an alternate acceptance predicate.
type acceptanceFixtureTransport func(*http.Request) (*http.Response, error)

func (f acceptanceFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPackageDigestAcceptanceUnavailableCrosscheck(t *testing.T) {
	const helper = "TOLLGATE_TEST_DIGEST_ACCEPTANCE"
	if mode := os.Getenv(helper); mode != "" {
		t.Setenv("TOLLGATE_DIGEST_CROSSCHECK", "1")
		data := fakeIPK(minPackageBytes + 512)
		digest := digestOf(data)
		assetURL := feedAssetURL("aarch64_cortex-a53", testTargetFor("aarch64_cortex-a53"), ".ipk")
		name := assetNameFromURL(assetURL)
		apiCalls, assetCalls := 0, 0
		old := http.DefaultTransport
		http.DefaultTransport = acceptanceFixtureTransport(func(r *http.Request) (*http.Response, error) {
			code, body := 200, ""
			switch {
			case r.URL.String() == releaseAssetDir(assetURL)+sha256SumsAssetName:
				body = digest + "  " + name + "\n"
			case strings.HasPrefix(r.URL.String(), githubAPIBase+"/repos/"):
				apiCalls++
				if mode == "unavailable" {
					code, body = 503, `{"message":"fixture unavailable"}`
				} else {
					body = fmt.Sprintf(`{"assets":[{"name":%q,"digest":"sha256:%s"}]}`, name, digest)
				}
			case r.URL.String() == assetURL:
				assetCalls++
				body = string(data)
			default:
				t.Errorf("unexpected request blocked (no network): %s", r.URL)
				return nil, fmt.Errorf("unexpected fixture request")
			}
			return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})
		t.Cleanup(func() {
			http.DefaultTransport = old
			t.Logf("offline fixture: api=%d asset=%d; no network transport", apiCalls, assetCalls)
			if apiCalls == 0 {
				t.Error("acceptance never attempted the cross-check")
			}
			if mode == "unavailable" && assetCalls != 0 {
				t.Error("download proceeded without independent proof")
			}
		})
		TestLivePackageDigestRejectsCorruptedBytes(t)
		return
	}
	for _, mode := range []string{"unavailable", "agree"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPackageDigestAcceptanceUnavailableCrosscheck$", "-test.v", "-test.timeout=10s")
			cmd.Env = append(os.Environ(), helper+"="+mode)
			output, err := cmd.CombinedOutput()
			text := string(output)
			t.Log(text)
			if ctx.Err() != nil {
				t.Fatalf("child timed out: %v", ctx.Err())
			}
			if strings.Contains(text, "--- SKIP") || strings.Contains(text, "unexpected request") {
				t.Fatalf("acceptance skipped or escaped fixture:\n%s", text)
			}
			if mode == "unavailable" {
				if err == nil {
					t.Fatalf("unavailable cross-check must fail acceptance, got exit zero:\n%s", text)
				}
				if !strings.Contains(text, "NOT an independent anchor") || !strings.Contains(text, "cross-check NOT RUN") || !strings.Contains(text, "offline fixture: api=1 asset=0") {
					t.Fatalf("failure did not prove unavailable-anchor gate:\n%s", text)
				}
			} else if err != nil || !strings.Contains(text, "corrupted copy rejected as expected") {
				t.Fatalf("agreeing control must complete real acceptance path: %v\n%s", err, text)
			}
		})
	}
}
