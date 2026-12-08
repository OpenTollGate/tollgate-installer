package app

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

func TestConfigJqCmdUsesReplaceAndPricing(t *testing.T) {
	price := 7
	cmd := configJqCmd(
		5,
		"0.9000",
		"0.1000",
		"",
		false,
		[]mintCfg{{URL: "https://new.example"}},
		120_000,
		&price,
	)

	for _, want := range []string{
		"--argjson ss 120000",
		"--argjson pp 7",
		"step_size=$ss",
		"price_per_step=$pp",
		".accepted_mints = $dm",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("configJqCmd missing %q:\n%s", want, cmd)
		}
	}
}

func TestConfigJqReplaceFilterBehavior(t *testing.T) {
	jqPath, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq not installed — skipping end-to-end jq filter test")
	}

	accepted := []mintCfg{{URL: "https://new.example"}}
	acceptedJSON, err := json.Marshal(accepted)
	if err != nil {
		t.Fatal(err)
	}

	filter := configJqReplaceFilter() + ` | .metric="milliseconds" | .step_size=$ss | .accepted_mints |= map(.price_per_step=$pp)`
	cmd := exec.Command(
		jqPath,
		"--argjson", "m", "5",
		"--argjson", "of", "0.9000",
		"--argjson", "df", "0.1000",
		"--argjson", "ss", "120000",
		"--argjson", "dm", string(acceptedJSON),
		"--arg", "mu", "",
		"--argjson", "pp", "7",
		filter,
	)
	cmd.Stdin = strings.NewReader(`{"margin":0,"profit_share":[{"identity":"owner","factor":1},{"identity":"developer","factor":0}],"accepted_mints":[{"url":"https://old.example"}]}`)
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("jq failed: %v\nstderr: %s", err, ee.Stderr)
		}
		t.Fatalf("jq failed to start: %v", err)
	}

	var got struct {
		Margin        int       `json:"margin"`
		Metric        string    `json:"metric"`
		StepSize      int       `json:"step_size"`
		AcceptedMints []mintCfg `json:"accepted_mints"`
		ProfitShare   []struct {
			Identity string  `json:"identity"`
			Factor   float64 `json:"factor"`
		} `json:"profit_share"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("merged config not valid JSON: %v\n%s", err, out)
	}
	if got.Margin != 5 {
		t.Errorf("margin = %d, want 5", got.Margin)
	}
	if got.Metric != "milliseconds" {
		t.Errorf("metric = %q, want milliseconds", got.Metric)
	}
	if got.StepSize != 120_000 {
		t.Errorf("step_size = %d, want 120000", got.StepSize)
	}
	if len(got.AcceptedMints) != 1 || got.AcceptedMints[0].URL != "https://new.example" {
		t.Fatalf("accepted_mints = %+v, want only https://new.example", got.AcceptedMints)
	}
	if got.AcceptedMints[0].PricePerStep != 7 {
		t.Errorf("price_per_step = %d, want 7", got.AcceptedMints[0].PricePerStep)
	}
	for _, ps := range got.ProfitShare {
		switch ps.Identity {
		case "owner":
			if ps.Factor != 0.9 {
				t.Errorf("owner factor = %v, want 0.9", ps.Factor)
			}
		case "developer":
			if ps.Factor != 0.1 {
				t.Errorf("developer factor = %v, want 0.1", ps.Factor)
			}
		}
	}
}
