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
	"io"
	"os"
	"strings"
	"testing"

	bufvalidate "buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
)

// Diffing can only speak where the read and write shapes actually differ. A
// subtree reached through the same message type on both sides carries no
// signal, and the index must say so rather than report every field settable.
func TestWriteShapeIndex_Authoritative(t *testing.T) {
	// client_options is the same message on read and write; cloud_storage is not.
	shared := &ProtoMessage{Name: "ClientOptions", GoName: "ClientOptions", Fields: []ProtoField{
		{Name: "client_id", Kind: KindString, Cardinality: "singular"},
	}}
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "client_options", Kind: KindMessage, Cardinality: "singular", Nested: shared},
		{
			Name: "cloud_storage", Kind: KindMessage, Cardinality: "singular",
			Nested: &ProtoMessage{Name: "CloudStorage", GoName: "Thing_CloudStorage", Fields: []ProtoField{
				{Name: "arn", Kind: KindString, Cardinality: "singular"},
			}},
		},
	}}
	write := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "client_options", Kind: KindMessage, Cardinality: "singular", Nested: shared},
		{
			Name: "cloud_storage", Kind: KindMessage, Cardinality: "singular",
			Nested: &ProtoMessage{Name: "CloudStorage", GoName: "ThingCreate_CloudStorage"},
		},
	}}

	idx := &WriteShapeIndex{create: map[string]bool{}, update: map[string]bool{}, sharedCreate: map[string]bool{}, sharedUpdate: map[string]bool{}, hasCreate: true}
	collectWritePaths(write, "", idx.create, map[string]bool{}, 0)
	markSharedSubtrees(read, write, "", idx.sharedCreate, map[string]bool{}, 0)

	if idx.SettableAuthoritative("client_options.client_id") {
		t.Error("a shared message carries no diffing signal — must not be authoritative")
	}
	if !idx.SettableAuthoritative("cloud_storage.arn") {
		t.Error("divergent shapes must stay authoritative")
	}
	if idx.Settable("cloud_storage.arn") {
		t.Error("arn is absent from the write shape")
	}
}

// Create and update authority are tracked separately. cluster's
// customer_managed_resources is the live case: CustomerManagedResources on both
// read and create, CustomerManagedResourcesUpdate on update. Sharing with
// create must not discard the update shape's signal.
func TestWriteShapeIndex_AuthoritySplitPerShape(t *testing.T) {
	cmr := &ProtoMessage{Name: "CMR", GoName: "CMR", Fields: []ProtoField{
		{Name: "vpc", Kind: KindString, Cardinality: "singular"},
	}}
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "cmr", Kind: KindMessage, Cardinality: "singular", Nested: cmr},
	}}
	create := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "cmr", Kind: KindMessage, Cardinality: "singular", Nested: cmr},
	}}
	update := &ProtoMessage{Name: "ThingUpdate", GoName: "ThingUpdate", Fields: []ProtoField{
		{
			Name: "cmr", Kind: KindMessage, Cardinality: "singular",
			Nested: &ProtoMessage{Name: "CMRUpdate", GoName: "CMRUpdate"},
		},
	}}

	idx := &WriteShapeIndex{
		create: map[string]bool{}, update: map[string]bool{},
		sharedCreate: map[string]bool{}, sharedUpdate: map[string]bool{},
		hasCreate: true,
	}
	collectWritePaths(create, "", idx.create, map[string]bool{}, 0)
	markSharedSubtrees(read, create, "", idx.sharedCreate, map[string]bool{}, 0)
	collectWritePaths(update, "", idx.update, map[string]bool{}, 0)
	markSharedSubtrees(read, update, "", idx.sharedUpdate, map[string]bool{}, 0)
	idx.hasUpdate = true

	if idx.SettableAuthoritative("cmr.vpc") {
		t.Error("create shares the read type — Settable carries no signal there")
	}
	if !idx.UpdatableAuthoritative("cmr.vpc") {
		t.Error("update diverges — Updatable must stay authoritative")
	}
	if idx.Updatable("cmr.vpc") {
		t.Error("cmr.vpc is absent from the update payload")
	}
}

// Without an update payload, "absent from the update shape" means unknown, not
// immutable. Otherwise every attribute on a create-only resource is flagged.
func TestWriteShapeIndex_NoUpdatePayload(t *testing.T) {
	idx := &WriteShapeIndex{
		create: map[string]bool{"name": true}, update: map[string]bool{},
		sharedCreate: map[string]bool{}, sharedUpdate: map[string]bool{},
		hasCreate: true,
	}
	if idx.UpdatableAuthoritative("name") {
		t.Error("no update payload resolved — nothing is decidable about updatability")
	}
}

// The diagnostics must be demonstrably capable of firing; a check never seen to
// warn is indistinguishable from one that cannot.
func TestMerge_WriteShapeDiagnostics_Fire(t *testing.T) {
	proto := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "server_owned", Kind: KindString, Cardinality: "singular"},
		{
			Name: "block", Kind: KindMessage, Cardinality: "singular",
			Nested: &ProtoMessage{Name: "Block", GoName: "Thing_Block", Fields: []ProtoField{
				{Name: "frozen", Kind: KindString, Cardinality: "singular"},
				{Name: "guarded", Kind: KindString, Cardinality: "singular"},
			}},
		},
	}}
	yes := true
	cfg := &Config{Fields: map[string]FieldConfig{
		"server_owned": {ComputedOnly: true},
		"block": {Fields: map[string]FieldConfig{
			"guarded": {Optional: &yes, PlanModifiers: []string{"RequiresReplaceIfConfigured"}},
		}},
	}}
	cfg.SetWriteShapeIndex(&WriteShapeIndex{
		create: map[string]bool{
			"server_owned": true, "block": true, "block.frozen": true, "block.guarded": true,
		},
		update:       map[string]bool{"server_owned": true, "block": true},
		sharedCreate: map[string]bool{},
		sharedUpdate: map[string]bool{},
		hasCreate:    true,
		hasUpdate:    true,
	})

	var warns []string
	Merge(proto, declareLifecycle(proto, cfg), "resource", nil, func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) })
	joined := strings.Join(warns, "\n")

	// Read-only although the payload accepts it: the schema's choice, no diagnostic.
	if strings.Contains(joined, "write-shape") {
		t.Errorf("computed_only over a writable field must pass silently; got:\n%s", joined)
	}
	// Settable, absent from the update payload, no RequiresReplace.
	if !strings.Contains(joined, "block.frozen") {
		t.Errorf("nested-rr did not fire for an uncovered leaf; got:\n%s", joined)
	}
	// A conditional RequiresReplaceIf* must not count as coverage.
	if !strings.Contains(joined, "block.guarded") {
		t.Errorf("conditional RequiresReplace must not count as covered; got:\n%s", joined)
	}
}

// declareLifecycle fills Optional+Computed for every proto field the config
// does not already give a lifecycle, recursing into nested messages. The
// generator supplies no default for a field the API accepts, so a fixture has
// to state one the same way a real schema.yaml does. A server-owned field is
// left unstated, as the generator derives it and rejects a restatement. Set
// the write-shape index on cfg first.
func declareLifecycle(proto *ProtoMessage, cfg *Config) *Config {
	if cfg.Fields == nil {
		cfg.Fields = map[string]FieldConfig{}
	}
	cfg.Fields = fillLifecycle(proto, cfg.Fields, cfg.WriteShapeIndex(), "")
	return cfg
}

func fillLifecycle(msg *ProtoMessage, fields map[string]FieldConfig, idx *WriteShapeIndex, prefix string) map[string]FieldConfig {
	if msg == nil {
		return fields
	}
	if fields == nil {
		fields = map[string]FieldConfig{}
	}
	yes := true
	for i := range msg.Fields {
		f := &msg.Fields[i]
		fc := fields[f.Name]
		stated := fc.Required || fc.ComputedOnly || fc.Optional != nil || fc.Computed != nil ||
			fc.Exclude || fc.Todo || fc.ProtoOnly
		path := joinPath(prefix, f.Name)
		if !stated && idx.ServerOwned(path) {
			continue
		}
		if !stated {
			fc.Optional = &yes
			fc.Computed = &yes
		}
		if f.Nested != nil && !fc.Exclude && !fc.Todo {
			fc.Fields = fillLifecycle(f.Nested, fc.Fields, idx, path)
		}
		fields[f.Name] = fc
	}
	return fields
}

// engineFixture models a block whose message type is the same on the read,
// create and update shapes, the way cluster's rpsql is: one leaf the server
// owns and marks OUTPUT_ONLY, one the caller sets.
func engineFixture() (read, create, update *ProtoMessage) {
	engine := &ProtoMessage{Name: "Engine", GoName: "Engine", Fields: []ProtoField{
		{Name: "replicas", Kind: KindInt32, Cardinality: "singular"},
		{Name: "url", Kind: KindString, Cardinality: "singular", OutputOnly: true},
	}}
	status := &ProtoMessage{Name: "Status", GoName: "Status", Fields: []ProtoField{
		{Name: "phase", Kind: KindString, Cardinality: "singular"},
	}}
	proxy := &ProtoMessage{Name: "Proxy", GoName: "Proxy", Fields: []ProtoField{
		{Name: "enabled", Kind: KindBool, Cardinality: "singular"},
	}}
	read = &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "engine", Kind: KindMessage, Cardinality: "singular", Nested: engine},
		{Name: "status", Kind: KindMessage, Cardinality: "singular", Nested: status},
		{Name: "proxy", Kind: KindMessage, Cardinality: "singular", Nested: proxy, OutputOnly: true},
	}}
	create = &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "engine", Kind: KindMessage, Cardinality: "singular", Nested: engine},
		{Name: "status", Kind: KindMessage, Cardinality: "singular", Nested: status, OutputOnly: true},
		{Name: "proxy", Kind: KindMessage, Cardinality: "singular", Nested: proxy},
	}}
	update = &ProtoMessage{Name: "ThingUpdate", GoName: "ThingUpdate", Fields: []ProtoField{
		{Name: "engine", Kind: KindMessage, Cardinality: "singular", Nested: engine},
		{Name: "proxy", Kind: KindMessage, Cardinality: "singular", Nested: proxy},
	}}
	return read, create, update
}

func engineIndex() *WriteShapeIndex {
	read, create, update := engineFixture()
	idx := newWriteShapeIndex()
	idx.addPayload(read, create, false)
	idx.addPayload(read, update, true)
	return idx
}

// OUTPUT_ONLY is read from the payload message, so it decides inside a shared
// message where diffing cannot. The same marking on the read message says
// nothing about the payload field and must not reach the verdict.
func TestWriteShapeIndex_OutputOnly(t *testing.T) {
	idx := engineIndex()

	cases := []struct {
		path string
		want bool
		why  string
	}{
		{"engine.url", true, "marked leaf inside a shared message"},
		{"engine.replicas", false, "unmarked sibling in the same shared message"},
		{"engine", false, "the container itself carries no marking"},
		{"status", true, "marked on the only payload that carries it"},
		{"status.phase", true, "a marked container owns everything below it"},
		{"proxy", false, "marked on the read message only"},
		{"proxy.enabled", false, "marked on the read message only"},
		{"absent", false, "a path on no payload is not a marked path"},
	}
	for _, c := range cases {
		if got := idx.OutputOnly(c.path); got != c.want {
			t.Errorf("OutputOnly(%q) = %v, want %v: %s", c.path, got, c.want, c.why)
		}
	}
}

// A field one payload marks and another accepts is still writable.
func TestWriteShapeIndex_OutputOnlyNeedsEveryCarryingPayload(t *testing.T) {
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "tier", Kind: KindString, Cardinality: "singular"},
	}}
	create := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "tier", Kind: KindString, Cardinality: "singular", OutputOnly: true},
	}}
	update := &ProtoMessage{Name: "ThingUpdate", GoName: "ThingUpdate", Fields: []ProtoField{
		{Name: "tier", Kind: KindString, Cardinality: "singular"},
	}}
	idx := newWriteShapeIndex()
	idx.addPayload(read, create, false)
	idx.addPayload(read, update, true)

	if idx.OutputOnly("tier") {
		t.Error("the update payload accepts tier; it is not server-owned")
	}
}

func mergeEngine(t *testing.T, fields map[string]FieldConfig) []error {
	t.Helper()
	read, _, _ := engineFixture()
	cfg := &Config{Fields: fields}
	cfg.SetWriteShapeIndex(engineIndex())
	_, _, _, errs := Merge(read, declareLifecycle(read, cfg), "resource", nil, func(string, ...any) {})
	return errs
}

func engineFields(url FieldConfig) map[string]FieldConfig {
	return map[string]FieldConfig{
		"engine": {Fields: map[string]FieldConfig{"url": url}},
	}
}

// Declaring a field user-settable when every payload marks it OUTPUT_ONLY
// fails generation: the value would be sent and silently discarded.
func TestMerge_SettableOverOutputOnlyFails(t *testing.T) {
	yes := true
	errs := mergeEngine(t, engineFields(FieldConfig{Optional: &yes}))

	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "engine.url") || !strings.Contains(errs[0].Error(), "OUTPUT_ONLY") {
		t.Fatalf("want one error naming engine.url and OUTPUT_ONLY, got %v", errs)
	}
}

// A computed_only that restates the derived lifecycle fails generation, so
// the yaml keeps only the statements that decide something.
func TestMerge_RedundantComputedOnlyFails(t *testing.T) {
	cases := map[string]map[string]FieldConfig{
		"engine.url": engineFields(FieldConfig{ComputedOnly: true}),
		"status":     {"status": {ComputedOnly: true}},
	}
	for path, fields := range cases {
		t.Run(path, func(t *testing.T) {
			errs := mergeEngine(t, fields)
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), path) || !strings.Contains(errs[0].Error(), "redundant") {
				t.Fatalf("want one redundancy error naming %s, got %v", path, errs)
			}
		})
	}
}

// updatable_out_of_band states that a side RPC writes the field, which is the
// one case where a settable attribute legitimately rides no payload.
func TestMerge_OutOfBandExemptFromOutputOnly(t *testing.T) {
	yes := true
	errs := mergeEngine(t, engineFields(FieldConfig{Optional: &yes, Computed: &yes, UpdatableOutOfBand: true}))
	if len(errs) != 0 {
		t.Fatalf("want no errors, got %v", errs)
	}
}

// A settable attribute that no payload carries fails generation too.
func TestMerge_SettableOnNoPayloadFails(t *testing.T) {
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "name", Kind: KindString, Cardinality: "singular"},
		{Name: "state", Kind: KindString, Cardinality: "singular"},
	}}
	create := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "name", Kind: KindString, Cardinality: "singular"},
	}}
	idx := newWriteShapeIndex()
	idx.addPayload(read, create, false)
	yes := true
	cfg := &Config{Fields: map[string]FieldConfig{
		"name":  {Required: true},
		"state": {Optional: &yes},
	}}
	cfg.SetWriteShapeIndex(idx)

	_, _, _, errs := Merge(read, cfg, "resource", nil, func(string, ...any) {})

	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "state") || !strings.Contains(errs[0].Error(), "no write payload") {
		t.Fatalf("want one error naming state and \"no write payload\", got %v", errs)
	}
}

// A container a side RPC writes takes its leaves with it: none of them rides
// a payload either.
func TestMerge_OutOfBandContainerExemptsItsLeaves(t *testing.T) {
	side := &ProtoMessage{Name: "Side", GoName: "Side", Fields: []ProtoField{
		{Name: "mode", Kind: KindString, Cardinality: "singular"},
	}}
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "name", Kind: KindString, Cardinality: "singular"},
		{Name: "side", Kind: KindMessage, Cardinality: "singular", Nested: side},
	}}
	create := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "name", Kind: KindString, Cardinality: "singular"},
	}}
	idx := newWriteShapeIndex()
	idx.addPayload(read, create, false)
	yes := true
	cfg := &Config{Fields: map[string]FieldConfig{
		"side": {Optional: &yes, Computed: &yes, UpdatableOutOfBand: true, Fields: map[string]FieldConfig{
			"mode": {Optional: &yes, Computed: &yes},
		}},
	}}
	cfg.SetWriteShapeIndex(idx)

	_, _, _, errs := Merge(read, declareLifecycle(read, cfg), "resource", nil, func(string, ...any) {})
	if len(errs) != 0 {
		t.Fatalf("want no errors, got %v", errs)
	}
}

// A field the create payload accepts and the update payload marks OUTPUT_ONLY
// cannot change in place.
func TestWriteShapeIndex_OutputOnlyOnUpdateIsNotUpdatable(t *testing.T) {
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "tier", Kind: KindString, Cardinality: "singular"},
		{Name: "name", Kind: KindString, Cardinality: "singular"},
	}}
	create := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "tier", Kind: KindString, Cardinality: "singular"},
		{Name: "name", Kind: KindString, Cardinality: "singular"},
	}}
	update := &ProtoMessage{Name: "ThingUpdate", GoName: "ThingUpdate", Fields: []ProtoField{
		{Name: "tier", Kind: KindString, Cardinality: "singular", OutputOnly: true},
		{Name: "name", Kind: KindString, Cardinality: "singular"},
	}}
	idx := newWriteShapeIndex()
	idx.addPayload(read, create, false)
	idx.addPayload(read, update, true)

	if !idx.Settable("tier") || idx.OutputOnly("tier") {
		t.Fatal("the create payload accepts tier; it stays settable")
	}
	if idx.Updatable("tier") {
		t.Error("Updatable(tier) = true; the update payload marks it OUTPUT_ONLY")
	}
	if !idx.Updatable("name") {
		t.Error("Updatable(name) = false; the update payload accepts it")
	}
	if top := idx.TopLevelUpdatePaths(); top["tier"] || !top["name"] {
		t.Errorf("TopLevelUpdatePaths = %v, want name without tier", top)
	}
}

// A oneof arm whose every leaf the payload marks OUTPUT_ONLY is reported by
// the server, so it keeps Computed like an arm with no payload leaf.
func TestMerge_OneofArmOfOutputOnlyLeavesKeepsComputed(t *testing.T) {
	arm := &ProtoMessage{Name: "Arm", GoName: "Arm", Fields: []ProtoField{
		{Name: "arn", Kind: KindString, Cardinality: "singular", OutputOnly: true},
	}}
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "reported", Kind: KindMessage, Cardinality: "singular", OneofName: "kind", Nested: arm},
	}}
	create := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "reported", Kind: KindMessage, Cardinality: "singular", OneofName: "kind", Nested: arm},
	}}
	idx := newWriteShapeIndex()
	idx.addPayload(read, create, false)
	cfg := &Config{}
	cfg.SetWriteShapeIndex(idx)

	attrs, _, _, errs := Merge(read, declareLifecycle(read, cfg), "resource", nil, func(string, ...any) {})
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if !attrs[0].Computed {
		t.Error("an arm with no writable leaf must keep Computed")
	}
}

// A marked payload field needs no statement and raises no write-shape warning.
func TestMerge_MarkedPayloadFieldIsDerivedQuietly(t *testing.T) {
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "state", Kind: KindString, Cardinality: "singular"},
	}}
	create := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "state", Kind: KindString, Cardinality: "singular", OutputOnly: true},
	}}
	idx := newWriteShapeIndex()
	idx.addPayload(read, create, false)
	cfg := &Config{}
	cfg.SetWriteShapeIndex(idx)

	var warns []string
	attrs, _, _, errs := Merge(read, cfg, "resource", nil, func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) })
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	assertComputedOnly(t, attrs, "state")
	if joined := strings.Join(warns, "\n"); strings.Contains(joined, "write-shape") {
		t.Errorf("want no write-shape warning, got:\n%s", joined)
	}
}

func findAttrPath(t *testing.T, attrs []SchemaAttr, path string) *SchemaAttr {
	t.Helper()
	cur := attrs
	var found *SchemaAttr
	for _, name := range strings.Split(path, ".") {
		found = nil
		for i := range cur {
			if cur[i].Name == name {
				found = &cur[i]
				break
			}
		}
		if found == nil {
			t.Fatalf("attr %q not found", path)
		}
		cur = found.NestedAttrs
	}
	return found
}

func assertComputedOnly(t *testing.T, attrs []SchemaAttr, path string) {
	t.Helper()
	if a := findAttrPath(t, attrs, path); !a.Computed || a.Optional || a.Required {
		t.Errorf("%s: want computed-only, got required=%v optional=%v computed=%v", path, a.Required, a.Optional, a.Computed)
	}
}

// engineSettableFields states a lifecycle for the settable attributes only,
// leaving every server-owned one for the generator to derive.
func engineSettableFields() map[string]FieldConfig {
	yes := true
	oc := FieldConfig{Optional: &yes, Computed: &yes}
	proxy := oc
	proxy.Fields = map[string]FieldConfig{"enabled": oc}
	engine := oc
	engine.Fields = map[string]FieldConfig{"replicas": oc}
	return map[string]FieldConfig{"engine": engine, "proxy": proxy}
}

func mergeEngineRaw(t *testing.T, fields map[string]FieldConfig) ([]SchemaAttr, []error, string) {
	t.Helper()
	read, _, _ := engineFixture()
	cfg := &Config{Fields: fields}
	cfg.SetWriteShapeIndex(engineIndex())
	var warns []string
	attrs, _, _, errs := Merge(read, cfg, "resource", nil, func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) })
	return attrs, errs, strings.Join(warns, "")
}

// A server-owned attribute needs no lifecycle statement: one no payload
// carries, one a payload marks OUTPUT_ONLY, and everything below either.
func TestMerge_DerivesComputedOnlyForServerOwned(t *testing.T) {
	attrs, errs, _ := mergeEngineRaw(t, engineSettableFields())
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	for _, path := range []string{"engine.url", "status", "status.phase"} {
		assertComputedOnly(t, attrs, path)
	}
	if missing := AttrsWithoutLifecycle(attrs); len(missing) != 0 {
		t.Errorf("attributes left without a lifecycle: %v", missing)
	}
	if a := findAttrPath(t, attrs, "engine.replicas"); !a.Optional {
		t.Error("engine.replicas is settable and must keep its stated lifecycle")
	}
}

// Derivation never guesses for a field the API accepts: silence there is
// still an undispositioned field.
func TestMerge_SettableWithoutLifecycleStaysUndeclared(t *testing.T) {
	fields := engineSettableFields()
	engine := fields["engine"]
	engine.Fields = nil
	fields["engine"] = engine

	attrs, _, _ := mergeEngineRaw(t, fields)

	missing := AttrsWithoutLifecycle(attrs)
	if len(missing) != 1 || missing[0] != "engine.replicas" {
		t.Errorf("want only engine.replicas undeclared, got %v", missing)
	}
}

// computed_only on a field the payload accepts is the provider declining to
// expose it. It is honoured without a diagnostic.
func TestMerge_ComputedOnlyOverSettableIsHonoured(t *testing.T) {
	fields := engineSettableFields()
	fields["engine"].Fields["replicas"] = FieldConfig{ComputedOnly: true}

	attrs, errs, warns := mergeEngineRaw(t, fields)

	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	assertComputedOnly(t, attrs, "engine.replicas")
	if strings.Contains(warns, "write-shape") {
		t.Errorf("unexpected write-shape diagnostic:\n%s", warns)
	}
}

// A oneof arm the payload carries but the server always rewrites is declared
// computed_only with a state pin, the way cluster declares
// maintenance_window_config.unspecified. The arm keeps both.
func TestMerge_ComputedOnlyOneofArmKeepsItsPin(t *testing.T) {
	window := &ProtoMessage{Name: "Window", GoName: "Window", Fields: []ProtoField{
		{Name: "anytime", Kind: KindBool, Cardinality: "singular", OneofName: "window"},
		{Name: "unspecified", Kind: KindBool, Cardinality: "singular", OneofName: "window"},
	}}
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "window", Kind: KindMessage, Cardinality: "singular", Nested: window},
	}}
	create := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "window", Kind: KindMessage, Cardinality: "singular", Nested: window},
	}}
	idx := newWriteShapeIndex()
	idx.addPayload(read, create, false)
	yes, no := true, false
	cfg := &Config{Fields: map[string]FieldConfig{
		"window": {Optional: &yes, Computed: &yes, Fields: map[string]FieldConfig{
			"anytime":     {Optional: &yes, Computed: &no},
			"unspecified": {ComputedOnly: true, PlanModifiers: []string{modUseStateForUnknown}},
		}},
	}}
	cfg.SetWriteShapeIndex(idx)

	attrs, _, _, errs := Merge(read, cfg, "resource", nil, func(string, ...any) {})

	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	assertComputedOnly(t, attrs, "window.unspecified")
	if a := findAttrPath(t, attrs, "window.unspecified"); !strings.Contains(a.PlanModifiers, "UseStateForUnknown") {
		t.Errorf("window.unspecified lost its state pin; plan modifiers: %q", a.PlanModifiers)
	}
}

// buf.validate marks a server-assigned id required on the read message. That
// rule must not make the attribute Required when the API accepts no value.
func TestMerge_ServerOwnedIgnoresProtoRequired(t *testing.T) {
	required := true
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "id", Kind: KindString, Cardinality: "singular", ValidateRules: &bufvalidate.FieldRules{Required: &required}},
		{Name: "name", Kind: KindString, Cardinality: "singular"},
	}}
	create := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "name", Kind: KindString, Cardinality: "singular"},
	}}
	idx := newWriteShapeIndex()
	idx.addPayload(read, create, false)
	cfg := &Config{Fields: map[string]FieldConfig{"name": {Required: true}}}
	cfg.SetWriteShapeIndex(idx)

	attrs, _, _, errs := Merge(read, cfg, "resource", nil, func(string, ...any) {})

	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	assertComputedOnly(t, attrs, "id")
	if v := findAttrPath(t, attrs, "id").Validators; v != "" {
		t.Errorf("a computed-only attribute takes no validators, got %q", v)
	}
}

// The identity field rides the update payload to address the row. Absent from
// the create payload, it is server-assigned and needs no statement; present
// there, as a user-chosen name is, it is the caller's.
func TestMerge_IdentityOnUpdateOnlyIsServerOwned(t *testing.T) {
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "id", Kind: KindString, Cardinality: "singular"},
		{Name: "name", Kind: KindString, Cardinality: "singular"},
	}}
	update := &ProtoMessage{Name: "ThingUpdate", GoName: "ThingUpdate", Fields: []ProtoField{
		{Name: "id", Kind: KindString, Cardinality: "singular"},
		{Name: "name", Kind: KindString, Cardinality: "singular"},
	}}
	merge := func(create *ProtoMessage, fields map[string]FieldConfig) ([]SchemaAttr, []error) {
		idx := newWriteShapeIndex()
		idx.addPayload(read, create, false)
		idx.addPayload(read, update, true)
		cfg := &Config{Fields: fields}
		cfg.SetWriteShapeIndex(idx)
		attrs, _, _, errs := Merge(read, cfg, "resource", nil, func(string, ...any) {})
		return attrs, errs
	}
	nameOnly := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "name", Kind: KindString, Cardinality: "singular"},
	}}

	t.Run("derived", func(t *testing.T) {
		attrs, errs := merge(nameOnly, map[string]FieldConfig{"name": {Required: true}})
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		assertComputedOnly(t, attrs, "id")
	})
	t.Run("restated", func(t *testing.T) {
		_, errs := merge(nameOnly, map[string]FieldConfig{"name": {Required: true}, "id": {ComputedOnly: true}})
		if len(errs) != 1 || !strings.Contains(errs[0].Error(), "redundant") {
			t.Fatalf("want one redundancy error, got %v", errs)
		}
	})
	t.Run("caller-chosen identity is not derived", func(t *testing.T) {
		attrs, errs := merge(update, map[string]FieldConfig{"name": {Required: true}, "id": {Required: true}})
		if len(errs) != 0 {
			t.Fatalf("unexpected errors: %v", errs)
		}
		if !findAttrPath(t, attrs, "id").Required {
			t.Error("an identity the create payload accepts keeps its stated lifecycle")
		}
	})
}

func noPayloadStateFixture() (*ProtoMessage, *WriteShapeIndex) {
	status := &ProtoMessage{Name: "Status", GoName: "Status", Fields: []ProtoField{
		{Name: "phase", Kind: KindString, Cardinality: "singular"},
	}}
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "name", Kind: KindString, Cardinality: "singular"},
		{Name: "state", Kind: KindString, Cardinality: "singular"},
		{Name: "status", Kind: KindMessage, Cardinality: "singular", Nested: status},
	}}
	create := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "name", Kind: KindString, Cardinality: "singular"},
	}}
	idx := newWriteShapeIndex()
	idx.addPayload(read, create, false)
	return read, idx
}

// A rename does not hide the yaml entry from the verdict: a lifecycle stated
// on a renamed server-owned field is still judged, not overwritten.
func TestMerge_RenamedServerOwnedFieldKeepsItsStatement(t *testing.T) {
	read, idx := noPayloadStateFixture()
	yes := true
	cfg := &Config{Fields: map[string]FieldConfig{
		"name":  {Required: true},
		"state": {Rename: "lifecycle_state", Optional: &yes},
	}}
	cfg.SetWriteShapeIndex(idx)

	_, _, _, errs := Merge(read, cfg, "resource", nil, func(string, ...any) {})
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "on no write payload") {
		t.Fatalf("want one no-payload error for the renamed field, got %v", errs)
	}
}

// An extra attribute states its own lifecycle whatever proto field it reads.
func TestMerge_ExtraOverServerOwnedFieldStatesComputedOnly(t *testing.T) {
	read, idx := noPayloadStateFixture()
	cfg := &Config{Fields: map[string]FieldConfig{
		"name":       {Required: true},
		"state_copy": {Extra: true, Type: "string", ComputedOnly: true, FromProto: "state"},
	}}
	cfg.SetWriteShapeIndex(idx)

	attrs, _, _, errs := Merge(read, cfg, "resource", nil, func(string, ...any) {})
	if len(errs) != 0 {
		t.Fatalf("want no errors, got %v", errs)
	}
	assertComputedOnly(t, attrs, "state_copy")
}

// The classifier judges a child's pin against the container's final
// lifecycle, derived or stated.
func TestMerge_ClassifierSeesDerivedContainer(t *testing.T) {
	read, idx := noPayloadStateFixture()
	cfg := &Config{Fields: map[string]FieldConfig{
		"name": {Required: true},
		"status": {Fields: map[string]FieldConfig{
			"phase": {PlanModifiers: []string{"UseNonNullStateForUnknown"}},
		}},
	}}
	cfg.SetWriteShapeIndex(idx)

	// The classifier writes its verdict to stderr.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	_, _, _, errs := Merge(read, cfg, "resource", nil, func(string, ...any) {})
	os.Stderr = stderr
	_ = w.Close()
	out, _ := io.ReadAll(r)
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	joined := string(out)
	if strings.Contains(joined, "override is redundant") || !strings.Contains(joined, "conflicts with classifier") {
		t.Errorf("want a classifier conflict for status.phase, got:\n%s", joined)
	}
}
