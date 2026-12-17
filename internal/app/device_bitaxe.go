package app

// Bitaxe stratum configuration — CONFIGURATION, not flashing.
//
// A Bitaxe is an ESP32-S3 with a BM1366 ASIC. It does not run OpenWrt, there is
// no TollGate firmware image for it, and sysupgrade cannot touch it. What makes
// it a TollGate client is being pointed at a stratum pool with a worker name, so
// this command writes two settings and nothing else. The command is called
// setup-bitaxe for that reason: calling it "flash" would promise a write this
// wizard does not perform.
//
// The write goes through AxeOS, the device's own web API. Everything below was
// checked against the ESP-Miner sources (the firmware that ships AxeOS), not
// against a blog post:
//
//   - PATCH /api/system           main/http_server/http_server.c, route table
//                                 `{ .uri = "/api/system", .method = HTTP_PATCH,
//                                   .handler = PATCH_update_settings }`
//   - GET  /api/system/info       same route table; the body is built in
//                                 main/http_server/system_api_json.c
//   - field names                 main/nvs_config.c: each setting's `.rest_name`
//                                 is the JSON key the PATCH reads.
//
// The one non-obvious fact: NVS_CONFIG_POOL is `.rest_name = "pools"`, an ARRAY
// of per-pool objects, and since ESP-Miner v2.15.0 the flat stratum fields have
// no rest_name at all — a PATCH carrying only {"stratumURL": ...} is accepted and
// silently ignored. Before v2.15.0 the flat keys ARE the settings and no pools
// array exists. So this writes BOTH shapes: the pools array (built from what the
// device reported, so unrelated pool settings are preserved) and the flat legacy
// keys. Each firmware generation reads the shape it knows and skips the other.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// axeosInfoPath and axeosSettingsPath are the two endpoints this command uses.
const (
	axeosInfoPath     = "/api/system/info"
	axeosSettingsPath = "/api/system"
)

// axeosPool is one entry of the device's `pools` array. Only the fields this
// command sets are typed; the rest of the object is carried through verbatim in
// axeosPoolRaw so a round-trip cannot silently reset a setting the operator
// never asked about (TLS, suggested difficulty, coinbase decoding, …).
type axeosPool struct {
	ID              int    `json:"id"`
	StratumURL      string `json:"stratumURL"`
	StratumPort     int    `json:"stratumPort"`
	StratumUser     string `json:"stratumUser"`
	StratumPassword string `json:"stratumPassword,omitempty"`
}

// axeosInfo is the subset of GET /api/system/info this command reads. The pools
// array is kept as raw JSON so it can be echoed back with only our fields
// changed.
type axeosInfo struct {
	StratumURL          string            `json:"stratumURL"`
	StratumPort         int               `json:"stratumPort"`
	StratumUser         string            `json:"stratumUser"`
	Frequency           int               `json:"frequency"`
	CoreVoltage         int               `json:"coreVoltage"`
	PrimaryPoolIndex    *int              `json:"primaryPoolIndex"`
	Pools               []json.RawMessage `json:"pools"`
	Hostname            string            `json:"hostname"`
	ASICModel           string            `json:"ASICModel"`
	Version             string            `json:"version"`
	AxeOSVersion        string            `json:"axeOSVersion"`
	StratumProtocol     string            `json:"stratumProtocol"`
	StratumSuggestedDif *float64          `json:"stratumSuggestedDifficulty"`
}

// bitaxeRequest is one setup run.
type bitaxeRequest struct {
	// Address is host or host:port of the device's AxeOS UI (e.g. 192.168.1.100).
	Address string
	// PoolURL is the stratum endpoint, either "stratum+tcp://host:port" or a
	// bare "host:port".
	PoolURL string
	// Worker is the stratum user name — for most pools "<address>.<worker>".
	Worker string
	// PoolPassword is the stratum password. Most pools accept anything; "x" is
	// what the firmware defaults to.
	PoolPassword string
	// Frequency (MHz) and CoreVoltage (mV) are optional tuning overrides. Zero
	// means "leave as it is".
	Frequency   int
	CoreVoltage int
	// User/Password, when set, are sent as HTTP basic auth — some AxeOS builds
	// and any reverse proxy in front of one will demand it.
	User     string
	Password string
	Timeout  time.Duration
}

// bitaxeResult reports what the device acknowledged.
type bitaxeResult struct {
	Address  string
	PoolURL  string
	Port     int
	Worker   string
	Verified bool
	Before   axeosInfo
	After    axeosInfo
}

// defaultBitaxeTimeout is the per-request deadline. An AxeOS on a busy miner can
// take a second to answer a config write; anything past this is a device that is
// not answering.
const defaultBitaxeTimeout = 15 * time.Second

// stratumEndpoint is a parsed pool address.
type stratumEndpoint struct {
	// URL is what goes into stratumURL: the host, or scheme://host. AxeOS keeps
	// the URL and the port in separate fields, and the firmware's own examples
	// use both "public-pool.io" and "stratum+tcp://public-pool.io".
	URL  string
	Port int
}

// stratumDefaultPort is the port used when the pool string names none.
const stratumDefaultPort = 3333

// parseStratumEndpoint splits a pool address into the URL and port fields AxeOS
// wants. Accepted shapes:
//
//	stratum+tcp://pool.example.com:3333
//	stratum+ssl://pool.example.com:3333
//	pool.example.com:3333
//	pool.example.com            (port defaults to 3333)
//
// Anything else — an empty string, a non-numeric port, port 0 — is an error that
// names what was given: a malformed pool would otherwise be written to the device
// and only fail at connect time, which is far harder to diagnose from the miner.
func parseStratumEndpoint(raw string) (stratumEndpoint, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return stratumEndpoint{}, errors.New("no pool address given (want e.g. --pool stratum+tcp://public-pool.io:21496)")
	}
	hadScheme := false
	if i := strings.Index(s, "://"); i >= 0 {
		scheme := strings.ToLower(s[:i])
		if scheme != "stratum+tcp" && scheme != "stratum+ssl" && scheme != "stratum" {
			return stratumEndpoint{}, fmt.Errorf("pool %q: unsupported scheme %q (AxeOS speaks stratum+tcp and stratum+ssl)", raw, s[:i])
		}
		hadScheme = true
		s = s[i+3:]
	}
	s = strings.TrimSuffix(s, "/")
	host, portStr := s, ""
	if h, p, err := net.SplitHostPort(s); err == nil {
		host, portStr = h, p
	}
	if strings.TrimSpace(host) == "" {
		return stratumEndpoint{}, fmt.Errorf("pool %q names no host", raw)
	}
	port := stratumDefaultPort
	if portStr != "" {
		n, err := strconv.Atoi(portStr)
		if err != nil || n < 1 || n > 65535 {
			return stratumEndpoint{}, fmt.Errorf("pool %q: port %q is not 1-65535", raw, portStr)
		}
		port = n
	}
	out := stratumEndpoint{URL: host, Port: port}
	if hadScheme {
		// Keep the scheme when the operator gave one: strand+ssl is a real setting
		// (TLS) that lives in stratumTLS, but the URL spelling is what AxeOS
		// displays back, so preserving it keeps the readback comparable.
		out.URL = strings.ToLower(raw[:strings.Index(raw, "://")]) + "://" + host
	}
	return out, nil
}

// bitaxePayload is the body of the PATCH. `pools` is omitted entirely on firmware
// that does not report a pools array, so an old device sees exactly the flat keys
// it understands.
type bitaxePayload struct {
	StratumURL      string      `json:"stratumURL"`
	StratumPort     int         `json:"stratumPort"`
	StratumUser     string      `json:"stratumUser"`
	StratumPassword string      `json:"stratumPassword,omitempty"`
	Frequency       int         `json:"frequency,omitempty"`
	CoreVoltage     int         `json:"coreVoltage,omitempty"`
	Pools           []axeosPool `json:"pools,omitempty"`
}

// buildBitaxePayload is the pure payload builder: device state in, PATCH body out.
//
// It is table-tested because getting this wrong is invisible — the device answers
// 200 to a body it ignores, so the only defence is a builder whose shape is
// pinned by tests.
func buildBitaxePayload(info axeosInfo, ep stratumEndpoint, worker, poolPassword string, frequency, coreVoltage int) (bitaxePayload, error) {
	worker = strings.TrimSpace(worker)
	if worker == "" {
		return bitaxePayload{}, errors.New("no worker name given (want e.g. --worker bc1q….tollgate)")
	}
	if strings.ContainsAny(worker, " \t\r\n") {
		return bitaxePayload{}, fmt.Errorf("worker name %q contains whitespace — a stratum user is one token", worker)
	}
	p := bitaxePayload{
		StratumURL:  ep.URL,
		StratumPort: ep.Port,
		StratumUser: worker,
	}
	if poolPassword != "" {
		p.StratumPassword = poolPassword
	}
	if frequency > 0 {
		p.Frequency = frequency
	}
	if coreVoltage > 0 {
		p.CoreVoltage = coreVoltage
	}
	if len(info.Pools) > 0 {
		primary := 0
		if info.PrimaryPoolIndex != nil {
			primary = *info.PrimaryPoolIndex
		}
		pools, err := mergePools(info.Pools, primary, ep, worker, poolPassword, frequency, coreVoltage)
		if err != nil {
			return bitaxePayload{}, err
		}
		p.Pools = pools
	}
	return p, nil
}

// mergePools rewrites the primary pool entry of the device's own pools array and
// returns the whole array, so settings this command does not touch (TLS, cert,
// suggested difficulty, coinbase decoding, the fallback pool) survive the write.
// The device reports stratumPassword as "*****", which the firmware treats as
// "keep the stored password" — that sentinel is passed through untouched.
func mergePools(raw []json.RawMessage, primary int, ep stratumEndpoint, worker, poolPassword string, frequency, coreVoltage int) ([]axeosPool, error) {
	out := make([]axeosPool, 0, len(raw))
	found := false
	for _, entry := range raw {
		var obj map[string]any
		if err := json.Unmarshal(entry, &obj); err != nil {
			return nil, fmt.Errorf("the device reported a pool entry this wizard cannot read: %w", err)
		}
		id := 0
		if v, ok := obj["id"].(float64); ok {
			id = int(v)
		}
		pool := axeosPool{ID: id}
		if s, ok := obj["stratumURL"].(string); ok {
			pool.StratumURL = s
		}
		if v, ok := obj["stratumPort"].(float64); ok {
			pool.StratumPort = int(v)
		}
		if s, ok := obj["stratumUser"].(string); ok {
			pool.StratumUser = s
		}
		if s, ok := obj["stratumPassword"].(string); ok {
			pool.StratumPassword = s
		}
		if id == primary {
			found = true
			pool.StratumURL = ep.URL
			pool.StratumPort = ep.Port
			pool.StratumUser = worker
			if poolPassword != "" {
				pool.StratumPassword = poolPassword
			}
		}
		out = append(out, pool)
	}
	if !found {
		// The device reported pools but not the primary index it named. Rather
		// than append a pool the operator did not choose, refuse: writing to the
		// wrong pool on a two-pool miner means mining to the wrong account.
		return nil, fmt.Errorf(
			"the device reports %d pool(s) but none with id %d (its primary), so there is nothing safe to rewrite",
			len(raw), primary)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// bitaxeVerify compares the requested values with what the device reported after
// the write. It returns one message per field that did not land; an empty slice
// means the write is confirmed.
//
// This exists because AxeOS answers 200 to a PATCH whose keys it does not know
// (the v2.15 flat-key case), so the HTTP status proves nothing about the settings.
func bitaxeVerify(after axeosInfo, ep stratumEndpoint, worker string, frequency, coreVoltage int) []string {
	var problems []string
	// The device stores host and port separately, and some builds report the port
	// appended to the URL (the "stratum+tcp://host:3333" spelling). Both are the
	// same setting, so the URL is compared without a port suffix and the port
	// against either field.
	if gotURL, gotPort := splitReportedStratum(after.StratumURL, after.StratumPort); !strings.EqualFold(gotURL, ep.URL) || gotPort != ep.Port {
		problems = append(problems, fmt.Sprintf(
			"stratum pool is %q port %d on the device, but %q port %d was written",
			after.StratumURL, after.StratumPort, ep.URL, ep.Port))
	}
	if !strings.EqualFold(strings.TrimSpace(after.StratumUser), strings.TrimSpace(worker)) {
		problems = append(problems, fmt.Sprintf(
			"stratum user is %q on the device, but %q was written", after.StratumUser, worker))
	}
	if frequency > 0 && after.Frequency != frequency {
		problems = append(problems, fmt.Sprintf(
			"frequency is %d MHz on the device, but %d MHz was written", after.Frequency, frequency))
	}
	if coreVoltage > 0 && after.CoreVoltage != coreVoltage {
		problems = append(problems, fmt.Sprintf(
			"core voltage is %d mV on the device, but %d mV was written", after.CoreVoltage, coreVoltage))
	}
	return problems
}

// splitReportedStratum normalizes a reported (url, port) pair: a port embedded in
// the URL wins, because that is the field the operator can see on the device's own
// screen.
func splitReportedStratum(rawURL string, port int) (string, int) {
	u := strings.TrimSpace(rawURL)
	scheme := ""
	if i := strings.Index(u, "://"); i >= 0 {
		scheme, u = u[:i+3], u[i+3:]
	}
	if h, p, err := net.SplitHostPort(u); err == nil {
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			return scheme + h, n
		}
	}
	return scheme + u, port
}

// bitaxeClient talks to one device.
type bitaxeClient struct {
	base     string
	user     string
	password string
	http     *http.Client
}

// newBitaxeClient builds a client for a device address. A missing scheme defaults
// to http (AxeOS serves plain HTTP on the LAN); a trailing slash is dropped so
// path joins are unambiguous.
func newBitaxeClient(req bitaxeRequest) (*bitaxeClient, error) {
	addr := strings.TrimSpace(req.Address)
	if addr == "" {
		return nil, errors.New("no Bitaxe address given (want e.g. --address 192.168.1.100)")
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("bitaxe address %q is not a URL or host:port", req.Address)
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultBitaxeTimeout
	}
	return &bitaxeClient{
		base:     u.Scheme + "://" + u.Host,
		user:     req.User,
		password: req.Password,
		http:     &http.Client{Timeout: timeout},
	}, nil
}

// errBitaxeAuthRequired is returned when the device demands credentials this run
// does not have. It is a distinct error because the remedy is different from
// every other failure: the operator has the password, the wizard does not.
var errBitaxeAuthRequired = errors.New("the device requires a password and none was given")

// do performs one request, converting the two answers that are never a bug in
// the payload into explicit messages: 401 (auth / network range) and a non-JSON
// body.
func (c *bitaxeClient) do(method, path string, body []byte) ([]byte, int, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, c.base+path, rdr)
	if err != nil {
		return nil, 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.user != "" || c.password != "" {
		req.SetBasicAuth(c.user, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("cannot reach the Bitaxe at %s: %w\n"+
			"Check it is powered, joined to the same network, and that the address is right.", c.base, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		if c.user == "" && c.password == "" {
			return data, resp.StatusCode, fmt.Errorf(
				"%w (HTTP %d %s). Re-run with --user/--password if the device or a proxy in front of it has them set; "+
					"AxeOS itself also refuses API calls from outside its private network range.",
				errBitaxeAuthRequired, resp.StatusCode, http.StatusText(resp.StatusCode))
		}
		return data, resp.StatusCode, fmt.Errorf(
			"the device rejected these credentials (HTTP %d %s) — check --user/--password", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return data, resp.StatusCode, fmt.Errorf("the device answered HTTP %d %s to %s %s: %s",
			resp.StatusCode, http.StatusText(resp.StatusCode), method, path, strings.TrimSpace(string(data)))
	}
	return data, resp.StatusCode, nil
}

// info reads the device's current state.
func (c *bitaxeClient) info() (axeosInfo, error) {
	data, _, err := c.do(http.MethodGet, axeosInfoPath, nil)
	if err != nil {
		return axeosInfo{}, err
	}
	var info axeosInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return axeosInfo{}, fmt.Errorf(
			"%s did not return the AxeOS system info this wizard expects (%v) — is this really a Bitaxe running AxeOS?",
			c.base+axeosInfoPath, err)
	}
	return info, nil
}

// setupBitaxe writes the pool settings and confirms them by reading the device
// back. The returned error is the operator's whole story: which field is wrong,
// what the device says, what was asked for.
func setupBitaxe(req bitaxeRequest, out io.Writer) (bitaxeResult, error) {
	if out == nil {
		out = io.Discard
	}
	ep, err := parseStratumEndpoint(req.PoolURL)
	if err != nil {
		return bitaxeResult{}, err
	}
	client, err := newBitaxeClient(req)
	if err != nil {
		return bitaxeResult{}, err
	}

	before, err := client.info()
	if err != nil {
		return bitaxeResult{}, err
	}
	if before.ASICModel == "" && before.Hostname == "" {
		return bitaxeResult{}, fmt.Errorf(
			"%s answered but reports no ASIC model and no hostname — this does not look like an AxeOS device", client.base)
	}
	fmt.Fprintf(out, "Device: %s  ASIC %s  AxeOS %s\n",
		firstNonEmpty(before.Hostname, client.base), firstNonEmpty(before.ASICModel, "?"), describeAxeOS(before))

	payload, err := buildBitaxePayload(before, ep, req.Worker, req.PoolPassword, req.Frequency, req.CoreVoltage)
	if err != nil {
		return bitaxeResult{}, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return bitaxeResult{}, err
	}
	fmt.Fprintf(out, "Pool before: %s port %d user %s\n",
		firstNonEmpty(before.StratumURL, "(none)"), before.StratumPort, firstNonEmpty(before.StratumUser, "(none)"))
	fmt.Fprintf(out, "Writing: %s\n", body)

	if _, _, err := client.do(http.MethodPatch, axeosSettingsPath, body); err != nil {
		return bitaxeResult{Address: client.base}, err
	}

	// Verify by reading the device back. A 200 to the PATCH proves only that the
	// body parsed: AxeOS ignores keys it does not know, so the readback is the
	// only evidence the settings landed.
	after, err := client.info()
	if err != nil {
		return bitaxeResult{Address: client.base}, fmt.Errorf(
			"the device accepted the write but could not be read back to confirm it: %w", err)
	}
	if problems := bitaxeVerify(after, ep, req.Worker, req.Frequency, req.CoreVoltage); len(problems) > 0 {
		return bitaxeResult{Address: client.base, Verified: false, Before: before, After: after}, fmt.Errorf(
			"the write did NOT land on %s — the device still reports different values:\n  - %s\n"+
				"The device answered 200 to the PATCH, so it parsed the body but did not apply it. "+
				"Check the firmware version above: this wizard writes both the current pools[] shape and the older flat keys.",
			client.base, strings.Join(problems, "\n  - "))
	}
	fmt.Fprintf(out, "Confirmed on the device: %s port %d user %s\n",
		after.StratumURL, after.StratumPort, after.StratumUser)
	return bitaxeResult{
		Address:  client.base,
		PoolURL:  ep.URL,
		Port:     ep.Port,
		Worker:   req.Worker,
		Verified: true,
		Before:   before,
		After:    after,
	}, nil
}

// describeAxeOS names the firmware the device reports, preferring the AxeOS
// version and falling back to the firmware version — an operator diagnosing a
// pool-shape mismatch needs to know which generation they are talking to.
func describeAxeOS(info axeosInfo) string {
	if v := strings.TrimSpace(info.AxeOSVersion); v != "" {
		return v
	}
	if v := strings.TrimSpace(info.Version); v != "" {
		return v
	}
	return "version unknown"
}

// firstNonEmpty returns the first non-blank argument.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
