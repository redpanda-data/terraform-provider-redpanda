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

func mergeStatePin(t *testing.T, fc FieldConfig) (*Diagnostics, []error) {
	t.Helper()
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{{Name: "leaf", Kind: KindString, Cardinality: "singular"}}}
	cfg := &Config{APISchema: "Thing", Fields: map[string]FieldConfig{"leaf": fc}}
	d := collected(t, cfg)
	_, _, _, errs := Merge(proto, cfg, "resource", nil)
	return d, errs
}

// A state pin is redundant only where the generator adds the same one itself:
// on a computed attribute with no default.
func TestMerge_RedundantStatePinFails(t *testing.T) {
	yes, no := true, false
	pin := []string{modUseStateForUnknown}
	for _, c := range []struct {
		name      string
		fc        FieldConfig
		redundant bool
	}{
		{"computed, no default", FieldConfig{Optional: &yes, Computed: &yes, PlanModifiers: pin}, true},
		{"computed with a default", FieldConfig{Optional: &yes, Computed: &yes, Default: "x", PlanModifiers: pin}, false},
		{"not computed", FieldConfig{Optional: &yes, Computed: &no, PlanModifiers: pin}, false},
		{"beside None, which keeps the generator's pin off", FieldConfig{Optional: &yes, Computed: &yes, PlanModifiers: []string{modUseStateForUnknown, modNone}}, false},
		{"beside another modifier, where removal reorders the list", FieldConfig{Optional: &yes, Computed: &yes, PlanModifiers: []string{modRequiresReplace, modUseStateForUnknown}}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, errs := mergeStatePin(t, c.fc)
			if got := errorsMention(errs, "yaml leaf", modUseStateForUnknown, "redundant"); got != c.redundant {
				t.Fatalf("redundant error = %v, want %v: %v", got, c.redundant, errs)
			}
			if !c.redundant && len(errs) != 0 {
				t.Fatalf("unexpected errors: %v", errs)
			}
			if hasDiagnostic(d, SeverityInfo, "classifier", "leaf") {
				t.Fatalf("no informational finding is left for a state pin: %v", rendered(d))
			}
		})
	}
}

func TestMerge_RedundantMaskContractRequiresReplaceFails(t *testing.T) {
	yes := true
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{
		{Name: "fixed", Kind: KindString, Cardinality: "singular"},
		{Name: "loose", Kind: KindString, Cardinality: "singular"},
	}}
	cfg := &Config{APISchema: "Thing", Fields: map[string]FieldConfig{
		"fixed": {Optional: &yes, PlanModifiers: []string{modRequiresReplace}},
		"loose": {Optional: &yes},
	}}
	cfg.SetMaskContract(&MaskContract{TopLevel: map[string]bool{"loose": true}})
	collected(t, cfg)
	_, _, _, errs := Merge(proto, cfg, "resource", nil)
	if !errorsMention(errs, "yaml fixed", modRequiresReplace, "redundant") {
		t.Fatalf("want a redundant-RequiresReplace error, got %v", errs)
	}
}
