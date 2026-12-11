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
	"testing"
)

func mergeLocalOnly(t *testing.T, fields map[string]FieldConfig) ([]SchemaAttr, *Diagnostics, []error) {
	t.Helper()
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{{Name: "name", Kind: KindString, Cardinality: "singular"}}}
	yes := true
	fields["name"] = FieldConfig{Optional: &yes}
	cfg := &Config{APISchema: "Thing", Fields: fields}
	d := collected(t, cfg)
	attrs, _, _, errs := Merge(proto, cfg, "resource", nil)
	return attrs, d, errs
}

// A Terraform-only attribute takes every modifying directive a proto-backed
// one takes.
func TestMerge_LocalOnlyAttributeHonoursForceType(t *testing.T) {
	yes := true
	for name, fc := range map[string]FieldConfig{
		"extra":     {Extra: true, Type: "string", Optional: &yes, ForceType: AttrTypeBool},
		"synthetic": {Synthetic: true, Type: "string", Optional: &yes, ForceType: AttrTypeBool},
	} {
		t.Run(name, func(t *testing.T) {
			attrs, _, errs := mergeLocalOnly(t, map[string]FieldConfig{"local": fc})
			if len(errs) != 0 {
				t.Fatalf("unexpected errors: %v", errs)
			}
			if got := findAttrNamed(attrs, "local").AttrType; got != AttrTypeBool {
				t.Fatalf("AttrType = %s, want %s", got, AttrTypeBool)
			}
		})
	}
}

func TestMerge_LocalOnlyValidatorErrorNamesTheFullPath(t *testing.T) {
	yes := true
	_, _, errs := mergeLocalOnly(t, map[string]FieldConfig{
		"outer": {Synthetic: true, Optional: &yes, Fields: map[string]FieldConfig{
			"inner": {Type: "string", Optional: &yes, Validator: "NoSuchValidator"},
		}},
	})
	if !errorsMention(errs, "yaml outer.inner", "NoSuchValidator") {
		t.Fatalf("want the error to name outer.inner, got %v", errs)
	}
}

func TestMerge_LocalOnlyAttributeDirectives(t *testing.T) {
	yes := true
	attrs, _, errs := mergeLocalOnly(t, map[string]FieldConfig{
		"local": {
			Extra: true, Type: "string", Optional: &yes, Computed: &yes, Sensitive: true,
			Default: "x", DeprecationMessage: "use name", FlattenSkip: true,
			PlanModifiers: []string{modUseStateForUnknown}, Validator: "Password",
		},
		"fixed":  {Extra: true, Type: "bool", Required: true},
		"owned":  {Extra: true, Type: "string", ComputedOnly: true},
		"pinned": {Extra: true, Type: "string", Optional: &yes, Computed: &yes, PlanModifiers: []string{modUseNonNullStateForUnknown}},
	})
	// The one expected error is the diagnosis of pinned, counted below.
	if len(errs) != 1 {
		t.Fatalf("state-modifier diagnosis ran %d times for pinned, want 1: %v", len(errs), errs)
	}
	if !errorsMention(errs, "yaml pinned", "disagrees") {
		t.Fatalf("unexpected errors: %v", errs)
	}
	local := findAttrNamed(attrs, "local")
	if !local.Optional || !local.Computed || local.Required || !local.Sensitive || !local.FlattenSkip ||
		local.Default == "" || local.DeprecationMessage != "use name" || local.Validators == "" ||
		len(local.PlanModifierNames) != 1 || local.PlanModifierNames[0] != modUseStateForUnknown {
		t.Errorf("local = %+v", *local)
	}
	if fixed := findAttrNamed(attrs, "fixed"); !fixed.Required || fixed.Optional || fixed.Computed || fixed.AttrType != AttrTypeBool {
		t.Errorf("fixed = %+v", *fixed)
	}
	if owned := findAttrNamed(attrs, "owned"); !owned.Computed || owned.Optional || owned.Required {
		t.Errorf("owned = %+v", *owned)
	}
}

func TestMerge_LocalOnlyScalarWithFieldsFails(t *testing.T) {
	yes := true
	_, _, errs := mergeLocalOnly(t, map[string]FieldConfig{
		"local": {Synthetic: true, Optional: &yes, ForceType: AttrTypeBool, Fields: map[string]FieldConfig{
			"inner": {Type: "string", Optional: &yes},
		}},
	})
	if !errorsMention(errs, "yaml local", "fields", AttrTypeBool) {
		t.Fatalf("want an error for fields under a scalar, got %v", errs)
	}
}

func TestMerge_LocalOnlyNestedIgnoresElementType(t *testing.T) {
	yes := true
	for name, fc := range map[string]FieldConfig{
		"extra":     {Extra: true, Optional: &yes, ElementType: "string"},
		"synthetic": {Synthetic: true, Optional: &yes, ElementType: "string"},
	} {
		t.Run(name, func(t *testing.T) {
			fc.Fields = map[string]FieldConfig{"inner": {Extra: fc.Extra, Type: "string", Optional: &yes}}
			attrs, _, errs := mergeLocalOnly(t, map[string]FieldConfig{"local": fc})
			if len(errs) != 0 {
				t.Fatalf("unexpected errors: %v", errs)
			}
			if local := findAttrNamed(attrs, "local"); local.AttrType != AttrTypeSingleNested || local.ElementType != "" {
				t.Fatalf("AttrType = %s, ElementType = %q", local.AttrType, local.ElementType)
			}
		})
	}
}

// An explicit optional or computed beside computed_only wins, as it does on a
// proto-backed attribute.
func TestMerge_LocalOnlyExplicitLifecycleBeatsComputedOnly(t *testing.T) {
	yes := true
	attrs, _, errs := mergeLocalOnly(t, map[string]FieldConfig{
		"local": {Extra: true, Type: "string", ComputedOnly: true, Optional: &yes},
	})
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if local := findAttrNamed(attrs, "local"); !local.Optional || !local.Computed || local.Required {
		t.Fatalf("local = %+v", *local)
	}
}
