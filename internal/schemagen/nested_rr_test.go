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
	"reflect"
	"testing"
)

type nestedRRCase struct {
	leaf        FieldConfig
	block       FieldConfig
	inUpdate    bool
	sharedShape bool
	// blockAbsent leaves the whole block off the update payload.
	blockAbsent bool
	// outputOnlyOnUpdate marks the leaf OUTPUT_ONLY where the update carries it.
	outputOnlyOnUpdate bool
}

func mergeNestedRR(t *testing.T, c nestedRRCase) (*SchemaAttr, *Diagnostics, []error) {
	t.Helper()
	attrs, d, errs := mergeNestedRRAttrs(t, c)
	block := findAttrNamed(attrs, "block")
	if block == nil || findAttrNamed(block.NestedAttrs, "leaf") == nil {
		t.Fatalf("want block.leaf, got %+v (errs %v)", attrs, errs)
	}
	return findAttrNamed(block.NestedAttrs, "leaf"), d, errs
}

// mergeNestedRRAttrs merges a block with one proto leaf and one Terraform-only
// leaf, beside a top-level attribute the update payload does not carry.
func mergeNestedRRAttrs(t *testing.T, c nestedRRCase) ([]SchemaAttr, *Diagnostics, []error) {
	t.Helper()
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{
		{Name: "top", Kind: KindString, Cardinality: "singular"},
		{
			Name: "block", Kind: KindMessage, Cardinality: "singular",
			Nested: &ProtoMessage{Name: "Block", Fields: []ProtoField{
				{Name: "leaf", Kind: KindString, Cardinality: "singular"},
			}},
		},
	}}
	yes := true
	block := c.block
	block.Optional = &yes
	block.Fields = map[string]FieldConfig{"leaf": c.leaf, "local_only": {Extra: true, Type: "string", Optional: &yes}}
	cfg := &Config{APISchema: "Thing", Fields: map[string]FieldConfig{"block": block, "top": {Optional: &yes}}}
	idx := newWriteShapeIndex()
	idx.hasCreate, idx.hasUpdate = true, true
	idx.create["top"], idx.create["block"], idx.create["block.leaf"] = true, true, true
	idx.update["block"] = !c.blockAbsent
	if c.inUpdate || c.outputOnlyOnUpdate {
		idx.update["block.leaf"] = true
	}
	if c.outputOnlyOnUpdate {
		idx.behaviorUpdate["block.leaf"] = BehaviorOutputOnly
	}
	if c.sharedShape {
		idx.sharedUpdate["block"] = true
	}
	cfg.SetWriteShapeIndex(idx)
	d := collected(t, cfg)
	attrs, _, _, errs := Merge(proto, cfg, "resource", nil)
	return attrs, d, errs
}

func TestMerge_NestedRequiresReplaceFromUpdatePayload(t *testing.T) {
	yes := true
	rr := []string{modRequiresReplace}
	for _, c := range []struct {
		name string
		in   nestedRRCase
		want []string
	}{
		{"absent from the update payload", nestedRRCase{leaf: FieldConfig{Optional: &yes}}, rr},
		{"carried by the update payload", nestedRRCase{leaf: FieldConfig{Optional: &yes}, inUpdate: true}, nil},
		{"yaml states it on a carried leaf", nestedRRCase{leaf: FieldConfig{Optional: &yes, PlanModifiers: rr}, inUpdate: true}, rr},
		{"update payload shares the read message", nestedRRCase{leaf: FieldConfig{Optional: &yes}, sharedShape: true}, nil},
		{"yaml states it under a shared message", nestedRRCase{leaf: FieldConfig{Optional: &yes, PlanModifiers: rr}, sharedShape: true}, rr},
		{"required leaf", nestedRRCase{leaf: FieldConfig{Required: true}}, rr},
		{"the update payload marks it OUTPUT_ONLY", nestedRRCase{leaf: FieldConfig{Optional: &yes}, outputOnlyOnUpdate: true}, rr},
		{"computed-only leaf", nestedRRCase{leaf: FieldConfig{ComputedOnly: true}}, nil},
		{"written by a side call", nestedRRCase{leaf: FieldConfig{Optional: &yes}, block: FieldConfig{UpdatableOutOfBand: true}}, nil},
		{"yaml modifier stays ahead of the derived one", nestedRRCase{leaf: FieldConfig{Optional: &yes, Computed: &yes, PlanModifiers: []string{modUseStateForUnknown}}}, []string{modUseStateForUnknown, modRequiresReplace}},
	} {
		t.Run(c.name, func(t *testing.T) {
			leaf, _, errs := mergeNestedRR(t, c.in)
			if len(errs) != 0 {
				t.Fatalf("unexpected errors: %v", errs)
			}
			if !reflect.DeepEqual(leaf.PlanModifierNames, c.want) && (len(leaf.PlanModifierNames) != 0 || len(c.want) != 0) {
				t.Fatalf("plan modifiers = %v, want %v", leaf.PlanModifierNames, c.want)
			}
		})
	}
}

func TestMerge_NestedRequiresReplaceRestatedFails(t *testing.T) {
	yes := true
	_, _, errs := mergeNestedRR(t, nestedRRCase{leaf: FieldConfig{Optional: &yes, PlanModifiers: []string{modRequiresReplace}}})
	if !errorsMention(errs, "block.leaf", "RequiresReplace", "redundant") {
		t.Fatalf("want a redundant-RequiresReplace error, got %v", errs)
	}
}

// Only a nested proto leaf is marked: the mask contract owns the top level,
// a block is covered through its leaves, and a Terraform-only leaf is on no
// payload.
func TestMerge_NestedRequiresReplaceMarksOnlyNestedProtoLeaves(t *testing.T) {
	yes := true
	attrs, _, errs := mergeNestedRRAttrs(t, nestedRRCase{leaf: FieldConfig{Optional: &yes}, blockAbsent: true})
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	block := findAttrNamed(attrs, "block")
	for name, a := range map[string]*SchemaAttr{
		"top":              findAttrNamed(attrs, "top"),
		"block":            block,
		"block.local_only": findAttrNamed(block.NestedAttrs, "local_only"),
	} {
		if a == nil {
			t.Fatalf("%s missing from %+v", name, attrs)
		}
		if hasRequiresReplace(a.PlanModifierNames) {
			t.Errorf("%s is not a nested proto leaf and gets no marker: %v", name, a.PlanModifierNames)
		}
	}
	if leaf := findAttrNamed(block.NestedAttrs, "leaf"); !hasRequiresReplace(leaf.PlanModifierNames) {
		t.Errorf("block.leaf is marked: %v", leaf.PlanModifierNames)
	}
}

// A modifier that decides replacement or state for itself (a conditional
// replace, a write-once rule, None) is left alone: a plain marker beside it
// would undo the condition or replace on every plan.
func TestMerge_NestedLeafWithItsOwnModifierIsReported(t *testing.T) {
	yes := true
	for _, mod := range []string{"RequiresReplaceIfConfigured", "PublicSubnetsWriteOnce", "None"} {
		t.Run(mod, func(t *testing.T) {
			leaf, d, errs := mergeNestedRR(t, nestedRRCase{leaf: FieldConfig{Optional: &yes, Computed: &yes, PlanModifiers: []string{mod}}})
			if len(errs) != 0 {
				t.Fatalf("unexpected errors: %v", errs)
			}
			if hasRequiresReplace(leaf.PlanModifierNames) {
				t.Fatalf("no plain marker is added beside %s: %v", mod, leaf.PlanModifierNames)
			}
			if !hasDiagnostic(d, SeverityWarn, "nested-rr", "block.leaf") {
				t.Fatalf("want a nested-rr warning, got %s", rendered(d))
			}
		})
	}
}
