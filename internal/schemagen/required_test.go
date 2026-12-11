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

func requiredFixture(fc *FieldConfig, mark func(idx *WriteShapeIndex)) (*ProtoMessage, *Config) {
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{{
		Name: "spec", Kind: KindMessage, Cardinality: "singular",
		Nested: &ProtoMessage{Name: "Spec", Fields: []ProtoField{
			{Name: "size", Kind: KindString, Cardinality: "singular"},
		}},
	}}}
	yes := true
	spec := FieldConfig{Optional: &yes}
	if fc != nil {
		spec.Fields = map[string]FieldConfig{"size": *fc}
	}
	cfg := &Config{APISchema: "Thing", Fields: map[string]FieldConfig{"spec": spec}}
	idx := newWriteShapeIndex()
	idx.hasCreate, idx.hasUpdate = true, true
	for _, m := range []map[string]bool{idx.create, idx.update} {
		m["spec"], m["spec.size"] = true, true
	}
	if mark != nil {
		mark(idx)
	}
	cfg.SetWriteShapeIndex(idx)
	return proto, cfg
}

func mergeRequired(t *testing.T, proto *ProtoMessage, cfg *Config) (*SchemaAttr, *Diagnostics, []error) {
	t.Helper()
	d := collected(t, cfg)
	attrs, _, _, errs := Merge(proto, cfg, "resource", nil)
	for i := range attrs {
		for j := range attrs[i].NestedAttrs {
			if attrs[i].NestedAttrs[j].Name == "size" {
				return &attrs[i].NestedAttrs[j], d, errs
			}
		}
	}
	t.Fatalf("no size attribute; errs %v", errs)
	return nil, nil, nil
}

func byBehavior(idx *WriteShapeIndex) { idx.behaviorCreate["spec.size"] = BehaviorRequired }
func byRule(idx *WriteShapeIndex)     { idx.requiredCreate["spec.size"] = true }

func TestMerge_RequiredFromCreatePayload(t *testing.T) {
	yes := true
	for _, c := range []struct {
		name string
		fc   *FieldConfig
		mark func(*WriteShapeIndex)
		want bool
	}{
		{"REQUIRED behaviour", &FieldConfig{}, byBehavior, true},
		{"buf.validate required", &FieldConfig{}, byRule, true},
		{"neither", &FieldConfig{Optional: &yes}, nil, false},
		{"yaml alone still decides", &FieldConfig{Required: true}, nil, true},
		{"yaml optional wins", &FieldConfig{Optional: &yes}, byBehavior, false},
		{"only the update payload marks it", &FieldConfig{Optional: &yes}, func(idx *WriteShapeIndex) { idx.behaviorUpdate["spec.size"] = BehaviorRequired }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			proto, cfg := requiredFixture(c.fc, c.mark)
			leaf, _, errs := mergeRequired(t, proto, cfg)
			if len(errs) != 0 {
				t.Fatalf("unexpected errors: %v", errs)
			}
			if leaf.Required != c.want {
				t.Fatalf("Required = %v, want %v (%+v)", leaf.Required, c.want, leaf)
			}
			if c.want && (leaf.Optional || leaf.Computed) {
				t.Fatalf("a required attribute is neither optional nor computed: %+v", leaf)
			}
		})
	}
}

func TestMerge_RequiredRestatingCreatePayloadFails(t *testing.T) {
	for name, mark := range map[string]func(*WriteShapeIndex){"behaviour": byBehavior, "rule": byRule} {
		t.Run(name, func(t *testing.T) {
			proto, cfg := requiredFixture(&FieldConfig{Required: true}, mark)
			if _, _, errs := mergeRequired(t, proto, cfg); !errorsMention(errs, "spec.size", "required", "redundant") {
				t.Fatalf("want a redundant-required error, got %v", errs)
			}
		})
	}
}

func TestMerge_RequiredByAPIButNotBySchemaIsReported(t *testing.T) {
	yes := true
	proto, cfg := requiredFixture(&FieldConfig{Optional: &yes, Computed: &yes}, byBehavior)
	_, d, errs := mergeRequired(t, proto, cfg)
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if !hasDiagnostic(d, SeverityInfo, "required", "spec.size") {
		t.Fatalf("want an INFO required finding naming spec.size, got %s", rendered(d))
	}
}

// The read message describes what comes back, not what must be sent.
func TestMerge_ReadMessageRuleDoesNotMakeRequired(t *testing.T) {
	proto, cfg := requiredFixture(&FieldConfig{}, nil)
	proto.Fields[0].Nested.Fields[0].ValidateRules = fieldRulesRequired()
	leaf, _, _ := mergeRequired(t, proto, cfg)
	if leaf.Required {
		t.Fatalf("a rule on the read message alone does not make the attribute Required: %+v", leaf)
	}
}

func TestWriteShapeIndex_CreateRequired(t *testing.T) {
	payload := &ProtoMessage{Name: "ThingCreate", Fields: []ProtoField{
		{Name: "by_rule", Kind: KindString, Cardinality: "singular", ValidateRules: fieldRulesRequired()},
		{Name: "by_behavior", Kind: KindString, Cardinality: "singular", Behavior: BehaviorRequired},
		{Name: "output", Kind: KindString, Cardinality: "singular", Behavior: BehaviorRequired | BehaviorOutputOnly},
		{Name: "plain", Kind: KindString, Cardinality: "singular"},
	}}
	idx := newWriteShapeIndex()
	idx.addPayload(payload, payload, false)
	for path, want := range map[string]bool{"by_rule": true, "by_behavior": true, "output": false, "plain": false, "absent": false} {
		if got := idx.CreateRequired(path); got != want {
			t.Errorf("CreateRequired(%q) = %v, want %v", path, got, want)
		}
	}
	var none *WriteShapeIndex
	if none.CreateRequired("by_rule") {
		t.Error("a nil index requires nothing")
	}
}

func TestMerge_ComputedMirrorOfRequiredFieldIsNotReported(t *testing.T) {
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{{Name: "name", Kind: KindString, Cardinality: "singular"}}}
	cfg := &Config{APISchema: "Thing", Fields: map[string]FieldConfig{
		"name": {},
		"id":   {Extra: true, Type: "string", ComputedOnly: true, FromProto: "name"},
	}}
	idx := newWriteShapeIndex()
	idx.hasCreate = true
	idx.create["name"] = true
	idx.behaviorCreate["name"] = BehaviorRequired
	cfg.SetWriteShapeIndex(idx)
	d := collected(t, cfg)
	if _, _, _, errs := Merge(proto, cfg, "resource", nil); len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if hasDiagnostic(d, SeverityInfo, "required", "name") {
		t.Fatalf("the id mirror is not a looser attribute, got %s", rendered(d))
	}
}

func TestMerge_MirrorWithNoSettableSourceIsReported(t *testing.T) {
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{{Name: "name", Kind: KindString, Cardinality: "singular"}}}
	cfg := &Config{APISchema: "Thing", Fields: map[string]FieldConfig{
		"name": {ProtoOnly: true},
		"id":   {Extra: true, Type: "string", ComputedOnly: true, FromProto: "name"},
	}}
	idx := newWriteShapeIndex()
	idx.hasCreate = true
	idx.create["name"] = true
	idx.behaviorCreate["name"] = BehaviorRequired
	cfg.SetWriteShapeIndex(idx)
	d := collected(t, cfg)
	Merge(proto, cfg, "resource", nil)
	if !hasDiagnostic(d, SeverityInfo, "required", "name") {
		t.Fatalf("nothing settable carries the required field, want a finding, got %s", rendered(d))
	}
}
