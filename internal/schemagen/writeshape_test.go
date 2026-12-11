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
	"strings"
	"testing"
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

	// Marked read-only, but the payload accepts it.
	if !strings.Contains(joined, "write-shape") || !strings.Contains(joined, "server_owned") {
		t.Errorf("write-shape check did not fire; got:\n%s", joined)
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
// generator supplies no default, so a fixture has to state one the same way a
// real schema.yaml does. Otherwise it models a schema the generator rejects.
func declareLifecycle(proto *ProtoMessage, cfg *Config) *Config {
	if cfg.Fields == nil {
		cfg.Fields = map[string]FieldConfig{}
	}
	cfg.Fields = fillLifecycle(proto, cfg.Fields)
	return cfg
}

func fillLifecycle(msg *ProtoMessage, fields map[string]FieldConfig) map[string]FieldConfig {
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
		if !stated {
			fc.Optional = &yes
			fc.Computed = &yes
		}
		if f.Nested != nil && !fc.Exclude && !fc.Todo {
			fc.Fields = fillLifecycle(f.Nested, fc.Fields)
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
		"status": {ComputedOnly: true, Fields: map[string]FieldConfig{"phase": {ComputedOnly: true}}},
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

func TestMerge_ComputedOnlyOverOutputOnlyPasses(t *testing.T) {
	if errs := mergeEngine(t, engineFields(FieldConfig{ComputedOnly: true})); len(errs) != 0 {
		t.Fatalf("want no errors, got %v", errs)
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
		"side": {Optional: &yes, Computed: &yes, UpdatableOutOfBand: true},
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
	cfg := &Config{Fields: map[string]FieldConfig{
		"reported": {Fields: map[string]FieldConfig{"arn": {ComputedOnly: true}}},
	}}
	cfg.SetWriteShapeIndex(idx)

	attrs, _, _, errs := Merge(read, declareLifecycle(read, cfg), "resource", nil, func(string, ...any) {})
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if !attrs[0].Computed {
		t.Error("an arm with no writable leaf must keep Computed")
	}
}

// A read-only attribute over a marked payload field agrees with the payload,
// so the "payload accepts it" warning stays quiet.
func TestMerge_ComputedOnlyOverMarkedPayloadFieldDoesNotWarn(t *testing.T) {
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "state", Kind: KindString, Cardinality: "singular"},
	}}
	create := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "state", Kind: KindString, Cardinality: "singular", OutputOnly: true},
	}}
	idx := newWriteShapeIndex()
	idx.addPayload(read, create, false)
	cfg := &Config{Fields: map[string]FieldConfig{"state": {ComputedOnly: true}}}
	cfg.SetWriteShapeIndex(idx)

	var warns []string
	_, _, _, errs := Merge(read, cfg, "resource", nil, func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) })
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if joined := strings.Join(warns, "\n"); strings.Contains(joined, "write-shape") {
		t.Errorf("want no write-shape warning, got:\n%s", joined)
	}
}
