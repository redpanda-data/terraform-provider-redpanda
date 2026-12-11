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

import "testing"

type immutableCase struct {
	leaf FieldConfig
	// createOnly marks the leaf IMMUTABLE on the create payload alone.
	createOnly bool
}

func mergeImmutable(t *testing.T, c immutableCase) *Diagnostics {
	t.Helper()
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{{
		Name: "block", Kind: KindMessage, Cardinality: "singular",
		Nested: &ProtoMessage{Name: "Block", Fields: []ProtoField{
			{Name: "leaf", Kind: KindString, Cardinality: "singular"},
		}},
	}}}
	yes := true
	cfg := &Config{APISchema: "Thing", Fields: map[string]FieldConfig{
		"block": {Optional: &yes, Fields: map[string]FieldConfig{"leaf": c.leaf}},
	}}
	idx := newWriteShapeIndex()
	idx.hasCreate, idx.hasUpdate = true, true
	for _, p := range []string{"block", "block.leaf"} {
		idx.create[p], idx.update[p] = true, true
	}
	idx.behaviorCreate["block.leaf"] = BehaviorImmutable
	if !c.createOnly {
		idx.behaviorUpdate["block.leaf"] = BehaviorImmutable
	}
	cfg.SetWriteShapeIndex(idx)
	d := collected(t, cfg)
	if _, _, _, errs := Merge(proto, cfg, "resource", nil); len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	return d
}

func TestMerge_ImmutableOnUpdatePayload(t *testing.T) {
	yes := true
	for _, c := range []struct {
		name string
		in   immutableCase
		want bool
	}{
		{"settable with no guard", immutableCase{leaf: FieldConfig{Optional: &yes}}, true},
		{"state pin is not a guard", immutableCase{leaf: FieldConfig{Optional: &yes, Computed: &yes, Default: "x", PlanModifiers: []string{modUseStateForUnknown}}}, true},
		{"RequiresReplace", immutableCase{leaf: FieldConfig{Optional: &yes, PlanModifiers: []string{modRequiresReplace}}}, false},
		{"a modifier of its own", immutableCase{leaf: FieldConfig{Optional: &yes, PlanModifiers: []string{"PublicSubnetsWriteOnce"}}}, false},
		{"computed-only", immutableCase{leaf: FieldConfig{ComputedOnly: true}}, false},
		{"immutable on create only", immutableCase{leaf: FieldConfig{Optional: &yes}, createOnly: true}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := mergeImmutable(t, c.in)
			if got := hasDiagnostic(d, SeverityInfo, "immutable", "block.leaf"); got != c.want {
				t.Fatalf("immutable finding = %v, want %v; got %s", got, c.want, rendered(d))
			}
		})
	}
}
