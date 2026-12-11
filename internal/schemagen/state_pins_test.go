// Copyright 2026 Redpanda Data, Inc.
//
//    Licensed under the Apache License, Version 2.0 (the "License");
//    you may not use this file except in compliance with the License.
//    You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
//    Unless required by applicable law or agreed to in writing, software
//    distributed under the License is distributed on an "AS IS" BASIS,
//    WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
//    See the License for the specific language governing permissions and
//    limitations under the License.

package schemagen

import (
	"os"
	"path/filepath"
	"testing"
)

func mergeDisagreeingPin(t *testing.T, policy *StatePinPolicy) (*Diagnostics, []error) {
	t.Helper()
	yes := true
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{{Name: "leaf", Kind: KindString, Cardinality: "singular"}}}
	cfg := &Config{APISchema: "Thing", Fields: map[string]FieldConfig{
		"leaf": {Optional: &yes, Computed: &yes, PlanModifiers: []string{modUseNonNullStateForUnknown}},
	}}
	cfg.SetStatePinPolicy(policy)
	d := collected(t, cfg)
	_, _, _, errs := Merge(proto, cfg, "resource", nil)
	return d, errs
}

func TestMerge_StatePinDisagreeingWithTheGenerator(t *testing.T) {
	_, errs := mergeDisagreeingPin(t, nil)
	if !errorsMention(errs, "yaml leaf", modUseNonNullStateForUnknown, modUseStateForUnknown, "state_pins") {
		t.Fatalf("want an error naming both pins and the acknowledgement, got %v", errs)
	}

	policy := &StatePinPolicy{Entries: []SecretsEntry{
		{Schema: "Thing", Path: "leaf", Reason: "the server nulls it"},
		{Schema: "Thing", Path: "gone", Reason: "stale"},
		{Schema: "Other", Path: "leaf", Reason: "another schema"},
	}}
	d, errs := mergeDisagreeingPin(t, policy)
	if len(errs) != 0 || len(d.Entries()) != 0 {
		t.Fatalf("an acknowledged disagreement passes silently, got %v %v", errs, rendered(d))
	}
	if got := policy.Unused("Thing"); len(got) != 1 || got[0] != "Thing.gone" {
		t.Fatalf("Unused(Thing) = %v, want [Thing.gone]", got)
	}
}

func TestLoadStatePinPolicy(t *testing.T) {
	write := func(body string) string {
		path := filepath.Join(t.TempDir(), "codegen.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if _, err := LoadStatePinPolicy(filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Fatal("a missing policy file is an error")
	}
	if _, err := LoadStatePinPolicy(write("state_pins:\n  - schema: Thing\n    path: a.b\n")); err == nil {
		t.Fatal("an entry with no reason is rejected")
	}
	if _, err := LoadStatePinPolicy(write("state_pins:\n  - schema: Thing\n    path: a.b\n    reason: r\n    because: x\n")); err == nil {
		t.Fatal("an unknown key is rejected")
	}
	p, err := LoadStatePinPolicy(write("exclude: []\nstate_pins:\n  - schema: Thing\n    path: a.b\n    reason: r\n"))
	if err != nil || len(p.Entries) != 1 {
		t.Fatalf("want one entry, got %+v, %v", p, err)
	}
	if p, err := LoadStatePinPolicy(write("exclude: []\n")); err != nil || len(p.Entries) != 0 {
		t.Fatalf("no block is an empty policy, got %+v, %v", p, err)
	}
}

// A misspelled schema matches no invocation, so no run reports it stale.
func TestStatePinPolicy_EverySchemaExists(t *testing.T) {
	root := filepath.Join("..", "..", "redpanda", "resources")
	policy, err := LoadStatePinPolicy(filepath.Join(root, "codegen.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(policy.Entries) == 0 {
		t.Fatal("codegen.yaml acknowledges no state pin: the check would be inert")
	}
	paths, err := filepath.Glob(filepath.Join(root, "*", "schema.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, p := range paths {
		cfg, err := LoadConfig(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		known[cfg.APISchema] = true
	}
	for _, e := range policy.Entries {
		if !known[e.Schema] {
			t.Errorf("state_pins entry %s names no resource schema", e)
		}
	}
}
