package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Aquanodeio/aq/internal/api"
)

// The providers with an optional field, as GET /connector/providers sends them.
// `optional` is present only when true.
const optionalFieldProviders = `{"success":true,"data":{"providers":[
  {"provider":"akash","displayName":"Akash","fields":[
    {"name":"AKASH_MNEMONIC","label":"Mnemonic","secret":true},
    {"name":"AKASH_NODE_REST","label":"REST node URL","secret":false,"optional":true},
    {"name":"AKASH_GRPC_URL","label":"gRPC URL","secret":false,"optional":true},
    {"name":"AKASH_CHAIN_ID","label":"Chain ID","secret":false,"optional":true}]},
  {"provider":"aws","displayName":"AWS","fields":[
    {"name":"AWS_ACCESS_KEY_ID","label":"Access key ID","secret":true},
    {"name":"AWS_SECRET_ACCESS_KEY","label":"Secret access key","secret":true},
    {"name":"AWS_REGION","label":"Region","secret":false,"optional":true}]},
  {"provider":"hotaisle","displayName":"Hot Aisle","fields":[
    {"name":"HOTAISLE_API_KEY","label":"API key","secret":true},
    {"name":"HOTAISLE_TEAM_ID","label":"Team ID","secret":false,"optional":true},
    {"name":"HOTAISLE_DEPLOY_PRIVATE_KEY","label":"Deploy private key","secret":true,"optional":true}]}
]}}`

// pipeStdin feeds the real prompt, one line per field.
func pipeStdin(t *testing.T, input string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(input); err != nil {
		t.Fatal(err)
	}
	w.Close()
	oldStdin, oldReader := os.Stdin, stdinReader
	os.Stdin, stdinReader = r, nil
	t.Cleanup(func() { os.Stdin, stdinReader = oldStdin, oldReader; r.Close() })
}

var optionalFieldCases = []struct {
	name, provider, input string
	want                  map[string]any
	refused               string
}{
	{"aws region blank", "aws", "id\nsecret\n\n", map[string]any{"AWS_ACCESS_KEY_ID": "id", "AWS_SECRET_ACCESS_KEY": "secret"}, ""},
	{"aws region only spaces", "aws", "id\nsecret\n  \n", map[string]any{"AWS_ACCESS_KEY_ID": "id", "AWS_SECRET_ACCESS_KEY": "secret"}, ""},
	{"aws input ends after the required fields", "aws", "id\nsecret\n", map[string]any{"AWS_ACCESS_KEY_ID": "id", "AWS_SECRET_ACCESS_KEY": "secret"}, ""},
	{"aws region given", "aws", "id\nsecret\neu-west-1\n", map[string]any{"AWS_ACCESS_KEY_ID": "id", "AWS_SECRET_ACCESS_KEY": "secret", "AWS_REGION": "eu-west-1"}, ""},
	{"aws secret blank", "aws", "id\n\n\n", nil, "Secret access key is required"},
	{"aws input ends before a required field", "aws", "id\n", nil, "Secret access key"},
	{"hotaisle key only", "hotaisle", "key\n\n\n", map[string]any{"HOTAISLE_API_KEY": "key"}, ""},
	{"akash skips one of three", "akash", "words\n\ngrpc\n\n", map[string]any{"AKASH_MNEMONIC": "words", "AKASH_GRPC_URL": "grpc"}, ""},
}

func TestAccountsAddLeavesBlankOptionalFieldsOutOfTheFile(t *testing.T) {
	for _, c := range optionalFieldCases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("AQ_CONFIG_DIR", dir)
			client, _ := stub(t, map[string]string{"GET /connector/providers": optionalFieldProviders})
			pipeStdin(t, c.input)
			err := runAccountsAdd(accountsAddDeps{
				providers: client.ConnectorProviders, prompt: promptFromTerminal,
				verify: func(string, string) (string, error) { return "ok", nil },
				now:    time.Now, out: io.Discard,
			}, c.provider, "")
			raw, readErr := os.ReadFile(filepath.Join(dir, accountsFileName))
			if c.refused != "" {
				if err == nil || !strings.Contains(err.Error(), c.refused) || readErr == nil {
					t.Fatalf("err=%v file=%s; want a refusal naming %q and nothing stored", err, raw, c.refused)
				}
				return
			}
			if err != nil || readErr != nil {
				t.Fatal(err, readErr)
			}
			var stored map[string]map[string]any
			if err := json.Unmarshal(raw, &stored); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored[c.provider], c.want) {
				t.Errorf("stored %v, want exactly %v", stored[c.provider], c.want)
			}
		})
	}
}

func TestKeysAddLeavesBlankOptionalFieldsOutOfTheRequest(t *testing.T) {
	for _, c := range optionalFieldCases {
		t.Run(c.name, func(t *testing.T) {
			client, seen := stub(t, map[string]string{
				"GET /connector/providers":    optionalFieldProviders,
				"POST /connector/hosted-keys": `{"success":true,"data":{"provider":"x","fingerprint":"f","createdAt":"x","status":"ok"}}`,
			})
			pipeStdin(t, c.input)
			err := runKeysAdd(keysAddDeps{
				providers: client.ConnectorProviders, prompt: promptFromTerminal,
				add: client.AddHostedKey, out: io.Discard,
			}, c.provider)
			last := (*seen)[len(*seen)-1]
			if c.refused != "" {
				if err == nil || !strings.Contains(err.Error(), c.refused) || last.Method == "POST" {
					t.Fatalf("err=%v last=%s; want a refusal naming %q and no request", err, last.Method, c.refused)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if last.Method != "POST" || !reflect.DeepEqual(last.Body["fields"], c.want) {
				t.Errorf("sent %v, want fields exactly %v", last.Body, c.want)
			}
		})
	}
}

func TestOnlyOptionalPromptsSayOptional(t *testing.T) {
	client, _ := stub(t, map[string]string{"GET /connector/providers": optionalFieldProviders})
	list, err := client.ConnectorProviders()
	if err != nil {
		t.Fatal(err)
	}
	var aws api.ConnectorProvider
	for _, p := range list {
		if p.Provider == "aws" {
			aws = p
		}
	}
	var labels []string
	_, err = promptFields(aws, func(label string, _ bool) (string, error) {
		labels = append(labels, label)
		return "v", nil
	})
	if got := strings.Join(labels, ", "); err != nil || got != "Access key ID, Secret access key, Region (optional)" {
		t.Errorf("prompts = %q, %v", got, err)
	}
}
