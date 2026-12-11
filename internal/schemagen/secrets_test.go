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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func secretFixture(token FieldConfig, behavior FieldBehavior) (*ProtoMessage, *Config) {
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{{
		Name: "creds", Kind: KindMessage, Cardinality: "singular",
		Nested: &ProtoMessage{Name: "Creds", Fields: []ProtoField{
			{Name: "auth_token", Kind: KindString, Cardinality: "singular"},
		}},
	}}}
	yes := true
	cfg := &Config{APISchema: "Thing", Fields: map[string]FieldConfig{
		"creds": {Optional: &yes, Fields: map[string]FieldConfig{"auth_token": token}},
	}}
	idx := newWriteShapeIndex()
	idx.hasCreate, idx.hasUpdate = true, true
	for _, m := range []map[string]bool{idx.create, idx.update} {
		m["creds"], m["creds.auth_token"] = true, true
	}
	if behavior != 0 {
		idx.behaviorCreate["creds.auth_token"] = behavior
		idx.behaviorUpdate["creds.auth_token"] = behavior
	}
	cfg.SetWriteShapeIndex(idx)
	return proto, cfg
}

func mergeSecret(t *testing.T, proto *ProtoMessage, cfg *Config) (*SchemaAttr, []error) {
	t.Helper()
	collected(t, cfg)
	attrs, _, _, errs := Merge(proto, cfg, "resource", nil)
	for i := range attrs {
		for j := range attrs[i].NestedAttrs {
			if attrs[i].NestedAttrs[j].Name == "auth_token" {
				return &attrs[i].NestedAttrs[j], errs
			}
		}
	}
	return nil, errs
}

func errorsMention(errs []error, parts ...string) bool {
	for _, e := range errs {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(e.Error(), p)
		}
		if ok {
			return true
		}
	}
	return false
}

func TestMerge_InputOnlyLeafIsSensitive(t *testing.T) {
	yes := true
	proto, cfg := secretFixture(FieldConfig{Optional: &yes}, BehaviorInputOnly)
	leaf, errs := mergeSecret(t, proto, cfg)
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if leaf == nil || !leaf.Sensitive {
		t.Fatalf("an INPUT_ONLY leaf is Sensitive with no yaml statement, got %+v", leaf)
	}
}

func TestMerge_SensitiveRestatingInputOnlyFails(t *testing.T) {
	yes := true
	proto, cfg := secretFixture(FieldConfig{Optional: &yes, Sensitive: true}, BehaviorInputOnly)
	if _, errs := mergeSecret(t, proto, cfg); !errorsMention(errs, "creds.auth_token", "sensitive", "redundant") {
		t.Fatalf("want a redundant-sensitive error, got %v", errs)
	}
}

// The proto marks only some secrets; the name catches the rest.
func TestMerge_SecretNamedLeaf(t *testing.T) {
	yes := true
	ack := &SecretsPolicy{NotSecret: []SecretsEntry{{Schema: "Thing", Path: "creds.auth_token", Reason: "an opaque handle"}}}
	cases := []struct {
		name    string
		fc      FieldConfig
		policy  *SecretsPolicy
		wantErr bool
	}{
		{"settable and unmarked fails", FieldConfig{Optional: &yes}, nil, true},
		{"sensitive passes", FieldConfig{Optional: &yes, Sensitive: true}, nil, false},
		{"acknowledged passes", FieldConfig{Optional: &yes}, ack, false},
		{"server-issued fails too", FieldConfig{ComputedOnly: true}, nil, true},
		{"server-issued and sensitive passes", FieldConfig{ComputedOnly: true, Sensitive: true}, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			proto, cfg := secretFixture(c.fc, 0)
			if c.fc.ComputedOnly {
				cfg.SetWriteShapeIndex(nil)
			}
			cfg.SetSecretsPolicy(c.policy)
			_, errs := mergeSecret(t, proto, cfg)
			if got := errorsMention(errs, "creds.auth_token", "named like a secret"); got != c.wantErr {
				t.Fatalf("named-like-a-secret error = %v, want %v; errs %v", got, c.wantErr, errs)
			}
		})
	}
}

func TestMerge_WriteOnlyNeedsSensitive(t *testing.T) {
	yes := true
	exempt := &SecretsPolicy{WriteOnlyNotSensitive: []SecretsEntry{{Schema: "Thing", Path: "creds.auth_token", Reason: "until the attribute gains Sensitive"}}}
	cases := []struct {
		name    string
		fc      FieldConfig
		policy  *SecretsPolicy
		wantErr bool
	}{
		{"write-only alone fails", FieldConfig{Optional: &yes, WriteOnly: true}, nil, true},
		{"write-only and sensitive passes", FieldConfig{Optional: &yes, WriteOnly: true, Sensitive: true}, nil, false},
		{"exempted passes", FieldConfig{Optional: &yes, WriteOnly: true}, exempt, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			proto, cfg := secretFixture(c.fc, 0)
			cfg.SetSecretsPolicy(c.policy)
			_, errs := mergeSecret(t, proto, cfg)
			if got := errorsMention(errs, "creds.auth_token", "write_only"); got != c.wantErr {
				t.Fatalf("write-only error = %v, want %v; errs %v", got, c.wantErr, errs)
			}
		})
	}
}

func TestSecretsPolicy_Unused(t *testing.T) {
	yes := true
	policy := &SecretsPolicy{NotSecret: []SecretsEntry{
		{Schema: "Thing", Path: "creds.auth_token", Reason: "an opaque handle"},
		{Schema: "Thing", Path: "creds.gone_token", Reason: "left behind"},
		{Schema: "Other", Path: "secret", Reason: "another schema's"},
	}}
	proto, cfg := secretFixture(FieldConfig{Optional: &yes}, 0)
	cfg.SetSecretsPolicy(policy)
	mergeSecret(t, proto, cfg)
	got := policy.Unused("Thing")
	if len(got) != 1 || got[0] != "not_secret Thing.creds.gone_token" {
		t.Fatalf("want only the stale entry of this schema, got %v", got)
	}
}

func deepSecretAttrs(depth int) []SchemaAttr {
	leaf := SchemaAttr{Name: "key", ProtoName: "key", AttrType: AttrTypeString, Optional: true, Sensitive: true}
	for i := depth - 1; i >= 1; i-- {
		name := fmt.Sprintf("c%d", i)
		leaf = SchemaAttr{Name: name, ProtoName: name, AttrType: AttrTypeSingleNested, Optional: true, NestedAttrs: []SchemaAttr{leaf}}
	}
	return []SchemaAttr{leaf}
}

func deepSecretConfig(depth int) (cfg *Config, path string) {
	yes := true
	fields := map[string]FieldConfig{"key": {Optional: &yes}}
	path = "key"
	for i := depth - 1; i >= 1; i-- {
		name := fmt.Sprintf("c%d", i)
		fields = map[string]FieldConfig{name: {Optional: &yes, Fields: fields}}
		path = name + "." + path
	}
	cfg = &Config{APISchema: "Thing", Fields: fields}
	idx := newWriteShapeIndex()
	idx.hasCreate = true
	idx.create[path] = true
	idx.behaviorCreate[path] = BehaviorInputOnly
	cfg.SetWriteShapeIndex(idx)
	return cfg, path
}

// The generated carry-over reaches a leaf three containers down and no
// further; a secret the API never returns below that has to be carried
// somewhere or the next read plans it away.
func TestSecretCarryOver(t *testing.T) {
	for _, c := range []struct {
		name    string
		depth   int
		byHand  bool
		wantErr bool
	}{
		{"three containers is carried", 4, false, false},
		{"four containers is not", 5, false, true},
		{"four containers carried by hand", 5, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, path := deepSecretConfig(c.depth)
			if c.byHand {
				cfg.SetSecretsPolicy(&SecretsPolicy{CarriedByHand: []SecretsEntry{{Schema: "Thing", Path: path, Reason: "preserveThing"}}})
			}
			attrs := deepSecretAttrs(c.depth)
			var data ConversionData
			if err := planNestedPreserveBlocks(attrs, cfg, "", &data); err != nil {
				t.Fatal(err)
			}
			err := checkSecretCarryOver(attrs, cfg, &data)
			if (err != nil) != c.wantErr {
				t.Fatalf("carry-over error = %v, want error %v", err, c.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), path) {
				t.Fatalf("the error names the secret, got %v", err)
			}
		})
	}
}

func namedLeafFixture(protoName, kind string, fc FieldConfig) (*ProtoMessage, *Config) {
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{{Name: protoName, Kind: kind, Cardinality: "singular"}}}
	return proto, &Config{APISchema: "Thing", Fields: map[string]FieldConfig{protoName: fc}}
}

func TestMerge_SecretNames(t *testing.T) {
	yes := true
	for _, c := range []struct {
		name, protoName string
		kind            string
		fc              FieldConfig
		schemaType      string
		wantErr         bool
	}{
		{"bare key", "key", KindString, FieldConfig{Optional: &yes}, "resource", true},
		{"suffix _key", "signing_key", KindString, FieldConfig{Optional: &yes}, "resource", true},
		{"key as a prefix is not a secret", "key_id", KindString, FieldConfig{Optional: &yes}, "resource", false},
		{"renamed to a secret name", "value", KindString, FieldConfig{Optional: &yes, Rename: "api_token"}, "resource", true},
		{"a boolean carries no secret", "password_set", KindBool, FieldConfig{Optional: &yes}, "resource", false},
		{"datasource leaf", "auth_token", KindString, FieldConfig{}, "datasource", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			proto, cfg := namedLeafFixture(c.protoName, c.kind, c.fc)
			collected(t, cfg)
			_, _, _, errs := Merge(proto, cfg, c.schemaType, nil)
			if got := errorsMention(errs, "named like a secret"); got != c.wantErr {
				t.Fatalf("named-like-a-secret error = %v, want %v; errs %v", got, c.wantErr, errs)
			}
		})
	}
}

func TestSecretsPolicy_UnusedIsPerList(t *testing.T) {
	yes := true
	e := SecretsEntry{Schema: "Thing", Path: "creds.auth_token", Reason: "r"}
	policy := &SecretsPolicy{NotSecret: []SecretsEntry{e}, WriteOnlyNotSensitive: []SecretsEntry{e}}
	proto, cfg := secretFixture(FieldConfig{Optional: &yes, WriteOnly: true}, 0)
	cfg.SetSecretsPolicy(policy)
	mergeSecret(t, proto, cfg)
	got := policy.Unused("Thing")
	if len(got) != 1 || !strings.Contains(got[0], "not_secret") {
		t.Fatalf("the not_secret copy excused nothing, got %v", got)
	}
}

func TestSecretCarryOver_TopLevel(t *testing.T) {
	yes := true
	for _, c := range []struct {
		name    string
		fc      FieldConfig
		wantErr bool
	}{
		{"plain optional is not carried", FieldConfig{Optional: &yes}, true},
		{"flatten_from_prev carries it", FieldConfig{Optional: &yes, FlattenFromPrev: true}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg, _ := deepSecretConfig(1)
			cfg.Fields["key"] = c.fc
			attrs := deepSecretAttrs(1)
			var data ConversionData
			if err := planNestedPreserveBlocks(attrs, cfg, "", &data); err != nil {
				t.Fatal(err)
			}
			if err := checkSecretCarryOver(attrs, cfg, &data); (err != nil) != c.wantErr {
				t.Fatalf("carry-over error = %v, want error %v", err, c.wantErr)
			}
		})
	}
}

func TestLoadSecretsPolicy(t *testing.T) {
	write := func(body string) string {
		path := filepath.Join(t.TempDir(), "codegen.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if _, err := LoadSecretsPolicy(filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Fatal("a missing policy file is an error: an empty policy would hide a wrong path")
	}
	if _, err := LoadSecretsPolicy(write("secrets:\n  not_secret:\n    - schema: Thing\n      path: a.token\n")); err == nil {
		t.Fatal("an entry with no reason is rejected")
	}
	if _, err := LoadSecretsPolicy(write("secrets:\n  not_secrets:\n    - schema: Thing\n      path: a.token\n      reason: r\n")); err == nil {
		t.Fatal("an unknown list name is rejected")
	}
	p, err := LoadSecretsPolicy(write("exclude: []\nsecrets:\n  not_secret:\n    - schema: Thing\n      path: a.token\n      reason: r\n"))
	if err != nil || len(p.NotSecret) != 1 {
		t.Fatalf("want one entry, got %+v, %v", p, err)
	}
}

// A misspelled schema matches no invocation, so no run reports it stale.
func TestSecretsPolicy_EverySchemaExists(t *testing.T) {
	root := filepath.Join("..", "..", "redpanda", "resources")
	policy, err := LoadSecretsPolicy(filepath.Join(root, "codegen.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(root, "*", "schema*.yaml"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no schema yaml found: %v", err)
	}
	known := map[string]bool{}
	for _, path := range paths {
		cfg, err := LoadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		known[cfg.APISchema] = true
	}
	for _, list := range policy.lists() {
		for _, e := range list {
			if !known[e.Schema] {
				t.Errorf("secrets entry %s.%s names a schema no schema.yaml declares", e.Schema, e.Path)
			}
		}
	}
}
