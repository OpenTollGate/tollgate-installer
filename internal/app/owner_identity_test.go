package app

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Exercise the actual command, not a second implementation of its jq filter.
// Fixtures cover current defaults and the older owner placeholder schema.
func TestOwnerIdentityCommand(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Fatal("jq is required for the owner identity regression test")
	}
	for _, tc := range []struct{ name, input string }{
		{"fresh", `{"private_identities":[{"name":"merchant","private_key":"keep-secret"}],"public_identities":[{"name":"developer","pubkey":"keep-dev","lightning_address":"dev@example.com"}]}`},
		{"legacy", `{"private_identities":[{"name":"merchant","private_key":"keep-secret"}],"public_identities":[{"name":"developer","pubkey":"keep-dev","lightning_address":"dev@example.com"},{"name":"owner","pubkey":"keep-owner","lightning_address":"old@example.com","extra":"keep-extra"}]}`},
		{"missing-array", `{"private_identities":[]}`},
		{"null-array", `{"public_identities":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "identities.json")
			tmp := filepath.Join(dir, "ident.tmp")
			if err := os.WriteFile(file, []byte(tc.input), 0600); err != nil {
				t.Fatal(err)
			}
			// Deliberately hostile input tests quoting independently of HTTP validation.
			address := "owner'\"; touch " + filepath.Join(dir, "injected") + "; #$(echo bad)@wallet.example"
			command := strings.ReplaceAll(ownerIdentityJqCmd(address), "/etc/tollgate/identities.json", shellQuoteSingle(file))
			command = strings.ReplaceAll(command, "/tmp/ident.tmp", shellQuoteSingle(tmp))
			run := func() map[string]any {
				out, err := exec.Command("sh", "-c", command).CombinedOutput()
				if err != nil || strings.TrimSpace(string(out)) != "identities updated" {
					t.Fatalf("command: %v: %s", err, out)
				}
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				var result map[string]any
				if err = json.Unmarshal(data, &result); err != nil {
					t.Fatal(err)
				}
				return result
			}
			first := run()
			second := run()
			if !reflect.DeepEqual(first, second) {
				t.Fatal("owner update is not idempotent")
			}
			var before map[string]any
			if err := json.Unmarshal([]byte(tc.input), &before); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(first["private_identities"], before["private_identities"]) {
				t.Fatal("private identities changed")
			}
			owners := 0
			for _, value := range first["public_identities"].([]any) {
				identity := value.(map[string]any)
				switch identity["name"] {
				case "owner":
					owners++
					if identity["lightning_address"] != address {
						t.Fatalf("address was not passed literally: %v", identity)
					}
					if tc.name == "legacy" && (identity["pubkey"] != "keep-owner" || identity["extra"] != "keep-extra") {
						t.Fatal("legacy owner fields lost")
					}
					if tc.name != "legacy" && identity["pubkey"] != "not currently used" {
						t.Fatal("new owner schema changed")
					}
				case "developer":
					if !reflect.DeepEqual(value, before["public_identities"].([]any)[0]) {
						t.Fatal("developer identity changed")
					}
				default:
					t.Fatalf("unexpected public identity: %v", identity)
				}
			}
			if owners != 1 {
				t.Fatalf("got %d owners, want exactly one", owners)
			}
			if _, err := os.Stat(filepath.Join(dir, "injected")); !os.IsNotExist(err) {
				t.Fatal("shell injection executed")
			}
		})
	}
}

func TestOwnerIdentityCommandMissingFile(t *testing.T) {
	dir := t.TempDir()
	command := strings.ReplaceAll(ownerIdentityJqCmd("owner@example.com"), "/etc/tollgate/identities.json", shellQuoteSingle(filepath.Join(dir, "missing.json")))
	command = strings.ReplaceAll(command, "/tmp/ident.tmp", shellQuoteSingle(filepath.Join(dir, "ident.tmp")))
	out, err := exec.Command("sh", "-c", command).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "no identities" {
		t.Fatalf("missing backend config must degrade gracefully: %v: %s", err, out)
	}
}
