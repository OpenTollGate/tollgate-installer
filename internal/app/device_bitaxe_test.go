package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// A fake AxeOS is an httptest server that keeps a mutable settings object and
// answers GET /api/system/info from it, PATCH /api/system by merging the body
// into it. That models the real firmware's important property: it answers 200 to
// keys it does not know and leaves the stored value alone. A test that only
// checked the status code would pass on a write that changed nothing.
//
// The field names are the ones main/nvs_config.c's `.rest_name` declares, and the
// two shapes modelled here are what the real firmware speaks:
//
//   - v2.15+: `pools` is an array of per-pool objects; the flat stratum fields
//     have no rest_name and are ignored by the PATCH.
//   - pre-v2.15: the flat keys ARE the settings, and there is no pools array.

type fakeAxeOS struct {
	mu sync.Mutex
	// info is what GET returns and what PATCH merges into.
	info map[string]any
	// poolsMode selects which shape the fake accepts: "pools" (v2.15+) or
	// "flat" (older).
	poolsMode string
	// ignore is a set of JSON keys the fake deliberately does NOT store, to model
	// a firmware that silently drops a field.
	ignore map[string]bool
	// auth, when set, requires this basic-auth pair.
	user, password string
	// patches records every PATCH body, for assertions on what was sent.
	patches []map[string]any
}

func newFakeAxeOS(info map[string]any, poolsMode string) *fakeAxeOS {
	return &fakeAxeOS{info: info, poolsMode: poolsMode}
}

func (f *fakeAxeOS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.user != "" || f.password != "" {
		u, p, ok := r.BasicAuth()
		if !ok || u != f.user || p != f.password {
			w.Header().Set("WWW-Authenticate", `Basic realm="axeos"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/system/info":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(f.info)
	case r.Method == http.MethodPatch && r.URL.Path == "/api/system":
		body, _ := io.ReadAll(r.Body)
		var patch map[string]any
		if err := json.Unmarshal(body, &patch); err != nil {
			http.Error(w, "Invalid JSON", http.StatusBadRequest)
			return
		}
		f.patches = append(f.patches, patch)
		f.apply(patch)
		w.WriteHeader(http.StatusOK)
	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}

// apply merges a PATCH into the stored state the way the firmware does.
func (f *fakeAxeOS) apply(patch map[string]any) {
	if f.poolsMode == "pools" {
		// Only the pools array and the tuning fields are live settings; the flat
		// stratum keys have no rest_name in this generation and are ignored.
		if pools, ok := patch["pools"].([]any); ok {
			infoPools, _ := f.info["pools"].([]any)
			merged := mergeFakePools(infoPools, pools)
			f.info["pools"] = merged
			// The flat legacy keys are derived from the primary pool on read.
			primary := 0
			if p, ok := f.info["primaryPoolIndex"].(float64); ok {
				primary = int(p)
			}
			for _, p := range merged {
				obj, _ := p.(map[string]any)
				if int(asFloat(obj["id"])) != primary {
					continue
				}
				f.info["stratumURL"] = obj["stratumURL"]
				f.info["stratumPort"] = obj["stratumPort"]
				f.info["stratumUser"] = obj["stratumUser"]
			}
		}
	}
	if f.poolsMode == "flat" {
		for _, k := range []string{"stratumURL", "stratumPort", "stratumUser"} {
			if v, ok := patch[k]; ok && !f.ignore[k] {
				f.info[k] = v
			}
		}
	}
	for _, k := range []string{"frequency", "coreVoltage"} {
		if v, ok := patch[k]; ok && !f.ignore[k] {
			f.info[k] = v
		}
	}
}

func mergeFakePools(existing, patch []any) []any {
	byID := map[int]map[string]any{}
	var order []int
	for _, e := range existing {
		obj, _ := e.(map[string]any)
		if obj == nil {
			continue
		}
		id := int(asFloat(obj["id"]))
		byID[id] = obj
		order = append(order, id)
	}
	for _, p := range patch {
		obj, _ := p.(map[string]any)
		if obj == nil {
			continue
		}
		id := int(asFloat(obj["id"]))
		dst, ok := byID[id]
		if !ok {
			byID[id] = obj
			order = append(order, id)
			continue
		}
		for k, v := range obj {
			if k == "stratumPassword" && v == "*****" {
				continue // sentinel: keep the stored password
			}
			dst[k] = v
		}
	}
	out := make([]any, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	return out
}

func asFloat(v any) float64 {
	f, _ := v.(float64)
	return f
}

// defaultFakeInfo is a single-pool Bitaxe on v2.15 firmware, mining to the
// public-pool default — the state a device comes out of the box in.
func defaultFakeInfo() map[string]any {
	return map[string]any{
		"hostname":         "bitaxe",
		"ASICModel":        "BM1366",
		"version":          "v2.15.0",
		"axeOSVersion":     "2.2.1",
		"frequency":        float64(490),
		"coreVoltage":      float64(1150),
		"primaryPoolIndex": float64(0),
		"stratumURL":       "public-pool.io",
		"stratumPort":      float64(21496),
		"stratumUser":      "bc1qold.bitaxe",
		"pools": []any{
			map[string]any{
				"id": float64(0), "stratumURL": "public-pool.io", "stratumPort": float64(21496),
				"stratumUser": "bc1qold.bitaxe", "stratumPassword": "*****",
				"stratumTLS": float64(0), "stratumSuggestedDifficulty": float64(0),
			},
			map[string]any{
				"id": float64(1), "stratumURL": "solo.ckpool.org", "stratumPort": float64(3333),
				"stratumUser": "bc1qold.fallback", "stratumPassword": "*****",
			},
		},
	}
}

// ─── pure builder tests ──────────────────────────────────────────────────────

func TestParseStratumEndpoint(t *testing.T) {
	cases := []struct {
		in       string
		wantURL  string
		wantPort int
		wantErr  string
	}{
		{in: "stratum+tcp://public-pool.io:21496", wantURL: "stratum+tcp://public-pool.io", wantPort: 21496},
		{in: "stratum+ssl://pool.example.com:3333", wantURL: "stratum+ssl://pool.example.com", wantPort: 3333},
		{in: "public-pool.io:21496", wantURL: "public-pool.io", wantPort: 21496},
		{in: "pool.example.com", wantURL: "pool.example.com", wantPort: stratumDefaultPort},
		{in: "stratum+tcp://pool.example.com/", wantURL: "stratum+tcp://pool.example.com", wantPort: stratumDefaultPort},
		{in: "http://pool.example.com:3333", wantErr: "unsupported scheme"},
		{in: "pool.example.com:0", wantErr: "not 1-65535"},
		{in: "pool.example.com:http", wantErr: "not 1-65535"},
		{in: "", wantErr: "no pool address"},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			ep, err := parseStratumEndpoint(tc.in)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if ep.URL != tc.wantURL || ep.Port != tc.wantPort {
				t.Fatalf("parseStratumEndpoint(%q) = {%q, %d}, want {%q, %d}", tc.in, ep.URL, ep.Port, tc.wantURL, tc.wantPort)
			}
		})
	}
}

func TestBuildBitaxePayloadFlatFirmware(t *testing.T) {
	// No pools array: the payload must carry the flat keys and NO pools field.
	info := axeosInfo{StratumURL: "old.pool", StratumPort: 3333, StratumUser: "old.user"}
	ep, _ := parseStratumEndpoint("stratum+tcp://new.pool:21496")
	p, err := buildBitaxePayload(info, ep, "bc1qnew.tollgate", "x", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if p.Pools != nil {
		t.Errorf("payload carries a pools array for firmware that reports none: %+v", p.Pools)
	}
	if p.StratumURL != "stratum+tcp://new.pool" || p.StratumPort != 21496 || p.StratumUser != "bc1qnew.tollgate" {
		t.Fatalf("payload = %+v", p)
	}
	if p.StratumPassword != "x" {
		t.Errorf("password not carried: %+v", p)
	}
	body, _ := json.Marshal(p)
	for _, key := range []string{`"stratumURL":"stratum+tcp://new.pool"`, `"stratumPort":21496`, `"stratumUser":"bc1qnew.tollgate"`} {
		if !strings.Contains(string(body), key) {
			t.Errorf("body %s is missing %s", body, key)
		}
	}
	if strings.Contains(string(body), "pools") {
		t.Errorf("body carries pools for a flat firmware: %s", body)
	}
}

func TestBuildBitaxePayloadPreservesPoolSettings(t *testing.T) {
	// A v2.15 device with two pools: the primary is rewritten, the fallback pool
	// and every untouched setting survive, and the password sentinel is kept.
	raw := []json.RawMessage{
		json.RawMessage(`{"id":0,"stratumURL":"public-pool.io","stratumPort":21496,"stratumUser":"bc1qold.bitaxe","stratumPassword":"*****","stratumTLS":0,"stratumSuggestedDifficulty":0}`),
		json.RawMessage(`{"id":1,"stratumURL":"solo.ckpool.org","stratumPort":3333,"stratumUser":"bc1qold.fallback","stratumPassword":"*****","stratumTLS":2}`),
	}
	primary := 0
	info := axeosInfo{Pools: raw, PrimaryPoolIndex: &primary}
	ep, _ := parseStratumEndpoint("stratum+tcp://public-pool.io:21496")
	p, err := buildBitaxePayload(info, ep, "bc1qnew.tollgate", "", 550, 1200)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Pools) != 2 {
		t.Fatalf("pools = %+v, want both", p.Pools)
	}
	if p.Pools[0].StratumUser != "bc1qnew.tollgate" || p.Pools[0].StratumURL != "stratum+tcp://public-pool.io" {
		t.Errorf("primary pool not rewritten: %+v", p.Pools[0])
	}
	if p.Pools[0].StratumPassword != "*****" {
		t.Errorf("the keep-password sentinel was replaced: %q", p.Pools[0].StratumPassword)
	}
	if p.Pools[1].StratumUser != "bc1qold.fallback" || p.Pools[1].StratumURL != "solo.ckpool.org" {
		t.Errorf("the fallback pool was modified: %+v", p.Pools[1])
	}
	if p.Frequency != 550 || p.CoreVoltage != 1200 {
		t.Errorf("tuning not carried: %+v", p)
	}
}

func TestBuildBitaxePayloadRefusesMissingPrimaryPool(t *testing.T) {
	primary := 7
	raw := []json.RawMessage{json.RawMessage(`{"id":0,"stratumURL":"a","stratumPort":1,"stratumUser":"u"}`)}
	info := axeosInfo{Pools: raw, PrimaryPoolIndex: &primary}
	ep, _ := parseStratumEndpoint("pool.example.com:3333")
	_, err := buildBitaxePayload(info, ep, "w", "", 0, 0)
	if err == nil || !strings.Contains(err.Error(), "none with id 7") {
		t.Fatalf("err = %v, want a refusal naming the missing primary pool", err)
	}
}

func TestBuildBitaxePayloadRejectsEmptyWorker(t *testing.T) {
	info := axeosInfo{}
	ep, _ := parseStratumEndpoint("pool.example.com")
	for _, w := range []string{"", "   ", "has space"} {
		if _, err := buildBitaxePayload(info, ep, w, "", 0, 0); err == nil {
			t.Errorf("worker %q was accepted", w)
		}
	}
}

func TestBitaxeVerify(t *testing.T) {
	ep, _ := parseStratumEndpoint("stratum+tcp://public-pool.io:21496")
	cases := []struct {
		name    string
		after   axeosInfo
		freq    int
		volt    int
		problem string // "" = verified
	}{
		{
			name:  "exact match verifies",
			after: axeosInfo{StratumURL: "stratum+tcp://public-pool.io", StratumPort: 21496, StratumUser: "bc1q.tg"},
		},
		{
			name:  "a port embedded in the reported url still verifies",
			after: axeosInfo{StratumURL: "stratum+tcp://public-pool.io:21496", StratumPort: 0, StratumUser: "bc1q.tg"},
		},
		{
			name:    "a stale pool is reported",
			after:   axeosInfo{StratumURL: "old.pool", StratumPort: 3333, StratumUser: "bc1q.tg"},
			problem: "stratum pool is",
		},
		{
			name:    "a stale user is reported",
			after:   axeosInfo{StratumURL: "stratum+tcp://public-pool.io", StratumPort: 21496, StratumUser: "bc1qold"},
			problem: "stratum user is",
		},
		{
			name:    "a frequency that did not land is reported",
			after:   axeosInfo{StratumURL: "stratum+tcp://public-pool.io", StratumPort: 21496, StratumUser: "bc1q.tg", Frequency: 490},
			freq:    550,
			problem: "frequency is",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			problems := bitaxeVerify(tc.after, ep, "bc1q.tg", tc.freq, tc.volt)
			if tc.problem == "" {
				if len(problems) != 0 {
					t.Fatalf("unexpected problems: %v", problems)
				}
				return
			}
			joined := strings.Join(problems, "\n")
			if !strings.Contains(joined, tc.problem) {
				t.Fatalf("problems = %v, want one containing %q", problems, tc.problem)
			}
		})
	}
}

// ─── HTTP path, against a fake AxeOS ─────────────────────────────────────────

// TestSetupBitaxeAgainstFakeAxeOSPoolsShape is the v2.15+ happy path.
func TestSetupBitaxeAgainstFakeAxeOSPoolsShape(t *testing.T) {
	fake := newFakeAxeOS(defaultFakeInfo(), "pools")
	srv := httptest.NewServer(fake)
	defer srv.Close()

	var out strings.Builder
	res, err := setupBitaxe(bitaxeRequest{
		Address: srv.URL,
		PoolURL: "stratum+tcp://public-pool.io:21496",
		Worker:  "bc1qnew.tollgate",
	}, &out)
	if err != nil {
		t.Fatalf("setupBitaxe: %v\n%s", err, out.String())
	}
	if !res.Verified {
		t.Fatal("result is not verified")
	}
	if len(fake.patches) != 1 {
		t.Fatalf("PATCHes = %d, want 1", len(fake.patches))
	}
	patch := fake.patches[0]
	if _, ok := patch["pools"]; !ok {
		t.Errorf("the v2.15+ PATCH carried no pools array, which that firmware ignores: %v", patch)
	}
	if fake.info["stratumUser"] != "bc1qnew.tollgate" {
		t.Errorf("device did not store the worker: %v", fake.info["stratumUser"])
	}
}

// TestSetupBitaxeAgainstFakeAxeOSFlatShape is the older firmware path.
func TestSetupBitaxeAgainstFakeAxeOSFlatShape(t *testing.T) {
	info := map[string]any{
		"hostname": "bitaxe", "ASICModel": "BM1366", "version": "v2.11.0",
		"stratumURL": "public-pool.io", "stratumPort": float64(21496), "stratumUser": "bc1qold.bitaxe",
		"frequency": float64(490), "coreVoltage": float64(1150),
	}
	fake := newFakeAxeOS(info, "flat")
	srv := httptest.NewServer(fake)
	defer srv.Close()

	if _, err := setupBitaxe(bitaxeRequest{
		Address: srv.URL, PoolURL: "public-pool.io:21496", Worker: "bc1qnew.tollgate",
	}, io.Discard); err != nil {
		t.Fatalf("setupBitaxe: %v", err)
	}
	if fake.info["stratumUser"] != "bc1qnew.tollgate" {
		t.Errorf("flat firmware did not store the worker: %v", fake.info["stratumUser"])
	}
}

// TestSetupBitaxeFailsLoudlyWhenTheWriteDoesNotLand is the required check: the
// device answers 200 but echoes back different values, and the command must FAIL
// rather than report success. This is exactly what an older AxeOS does with a
// pools-only PATCH (or a v2.15 device with a flat-only one).
func TestSetupBitaxeFailsLoudlyWhenTheWriteDoesNotLand(t *testing.T) {
	fake := newFakeAxeOS(defaultFakeInfo(), "flat")
	// A firmware that parses the body but stores none of the stratum fields — the
	// hardest case, because nothing is obviously broken: HTTP is 200 and the
	// device keeps answering.
	fake.ignore = map[string]bool{"stratumURL": true, "stratumPort": true, "stratumUser": true}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	var out strings.Builder
	res, err := setupBitaxe(bitaxeRequest{
		Address: srv.URL, PoolURL: "stratum+tcp://public-pool.io:21496", Worker: "bc1qnew.tollgate",
	}, &out)
	if err == nil {
		t.Fatal("setupBitaxe reported success although the device kept its old values")
	}
	if !strings.Contains(err.Error(), "did NOT land") {
		t.Errorf("error does not say the write did not land:\n%v", err)
	}
	if !strings.Contains(strings.Join(bitaxeVerify(res.After, stratumEndpoint{URL: "stratum+tcp://public-pool.io", Port: 21496}, "bc1qnew.tollgate", 0, 0), "\n"), "stratum user is") {
		t.Errorf("readback does not show the disagreement: %+v", res.After)
	}
	if res.Verified {
		t.Error("result claims Verified on a failed write")
	}
}

// TestSetupBitaxeAuthRequired: a 401 with no credentials produces the distinct
// auth message, not a generic failure.
func TestSetupBitaxeAuthRequired(t *testing.T) {
	fake := newFakeAxeOS(defaultFakeInfo(), "pools")
	fake.user, fake.password = "admin", "hunter2"
	srv := httptest.NewServer(fake)
	defer srv.Close()

	_, err := setupBitaxe(bitaxeRequest{
		Address: srv.URL, PoolURL: "public-pool.io:21496", Worker: "w",
	}, io.Discard)
	if err == nil {
		t.Fatal("setupBitaxe succeeded against a device that requires auth")
	}
	if !strings.Contains(err.Error(), "requires a password") || !strings.Contains(err.Error(), "--user/--password") {
		t.Errorf("error does not explain the auth case:\n%v", err)
	}
	// With the right credentials the same device works.
	if _, err := setupBitaxe(bitaxeRequest{
		Address: srv.URL, PoolURL: "public-pool.io:21496", Worker: "w",
		User: "admin", Password: "hunter2",
	}, io.Discard); err != nil {
		t.Errorf("correct credentials were rejected: %v", err)
	}
}

// TestSetupBitaxeRejectsANonAxeOSServer: a plain web server must not be mistaken
// for a miner.
func TestSetupBitaxeRejectsANonAxeOSServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html>hello</html>"))
	}))
	defer srv.Close()
	_, err := setupBitaxe(bitaxeRequest{Address: srv.URL, PoolURL: "p:3333", Worker: "w"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "AxeOS") {
		t.Fatalf("err = %v, want a message naming AxeOS", err)
	}
}

// TestSetupBitaxeUnreachableIsActionable: no device at the address gives the
// cable/network hint rather than a bare dial error.
func TestSetupBitaxeUnreachableIsActionable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	addr := srv.URL
	srv.Close() // nothing is listening now
	_, err := setupBitaxe(bitaxeRequest{Address: addr, PoolURL: "p:3333", Worker: "w"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "cannot reach the Bitaxe") {
		t.Fatalf("err = %v, want an unreachable-device message", err)
	}
}

func TestNewBitaxeClientNormalizesAddress(t *testing.T) {
	c, err := newBitaxeClient(bitaxeRequest{Address: "192.168.1.100"})
	if err != nil {
		t.Fatal(err)
	}
	if c.base != "http://192.168.1.100" {
		t.Errorf("base = %q", c.base)
	}
	c, err = newBitaxeClient(bitaxeRequest{Address: "http://bitaxe.local/"})
	if err != nil {
		t.Fatal(err)
	}
	if c.base != "http://bitaxe.local" {
		t.Errorf("base = %q", c.base)
	}
	if _, err := newBitaxeClient(bitaxeRequest{Address: "  "}); err == nil {
		t.Error("an empty address was accepted")
	}
}
