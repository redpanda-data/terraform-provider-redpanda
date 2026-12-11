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
	"strings"
	"testing"
)

func TestEntryFor_FollowsRename(t *testing.T) {
	fields := map[string]FieldConfig{"cloudprovider": {Rename: "cloud_provider"}}
	renamed := &SchemaAttr{Name: "cloud_provider", ProtoName: "cloudprovider"}
	if entryFor(fields, renamed) == nil {
		t.Fatal("a renamed attribute resolves to the yaml entry keyed by its proto name")
	}
	if entryFor(fields, &SchemaAttr{Name: "other", ProtoName: "other"}) != nil {
		t.Fatal("an attribute with no yaml entry resolves to nil")
	}
	if entryFor(nil, renamed) != nil {
		t.Fatal("a nil map resolves to nil")
	}
}

func TestEntryWriteKey(t *testing.T) {
	cases := []struct {
		name string
		fc   FieldConfig
		want string
	}{
		{"plain", FieldConfig{}, "plain"},
		{"alias", FieldConfig{FromProto: "type"}, "type"},
		{"version", FieldConfig{ExpandProtoName: "redpanda_version"}, "redpanda_version"},
	}
	for _, c := range cases {
		if got := EntryWriteKey(c.name, &c.fc); got != c.want {
			t.Errorf("EntryWriteKey(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

// A yaml statement under a renamed container reaches the write-shape checks.
func TestMerge_OneofArmOverrideUnderRenamedContainer_Warns(t *testing.T) {
	proto := &ProtoMessage{
		Name: "Thing",
		Fields: []ProtoField{{
			Name: "cloudprovider", Kind: KindMessage, Cardinality: "singular",
			Nested: &ProtoMessage{Name: "Provider", Fields: []ProtoField{
				{Name: "aws", Kind: KindString, Cardinality: "singular", OneofName: "provider"},
			}},
		}},
	}
	yes := true
	cfg := &Config{Fields: map[string]FieldConfig{
		"cloudprovider": {Rename: "cloud_provider", Optional: &yes, Fields: map[string]FieldConfig{
			"aws": {Optional: &yes, Computed: &yes},
		}},
	}}
	cfg.SetWriteShapeIndex(&WriteShapeIndex{
		create:    map[string]bool{"cloudprovider": true, "cloudprovider.aws": true},
		update:    map[string]bool{"cloudprovider": true, "cloudprovider.aws": true},
		hasCreate: true,
		hasUpdate: true,
	})
	d := collected(t, cfg)
	Merge(proto, cfg, "resource", nil)
	if !hasDiagnostic(d, SeverityWarn, "oneof", "cloudprovider.aws") {
		t.Fatalf("want a oneof warning for the arm under the renamed container, got %v", d.Entries())
	}
}

// A child backed by expand_proto_name is judged under its write-shape name.
func TestAttrHasSettableLeaf_ChildKeyedByExpandProtoName(t *testing.T) {
	arm := &SchemaAttr{Name: "arm", ProtoName: "arm", NestedAttrs: []SchemaAttr{{Name: "token_wo"}}}
	fc := &FieldConfig{Fields: map[string]FieldConfig{"token_wo": {Extra: true, ExpandProtoName: "token"}}}
	idx := &WriteShapeIndex{create: map[string]bool{"arm": true, "arm.token": true}, hasCreate: true}
	if !attrHasSettableLeaf(arm, fc, "arm", idx) {
		t.Fatal("the arm carries a settable leaf under its write-shape name")
	}
}

func TestMaskContract_RenamedAttrKeyedByExpandProtoName(t *testing.T) {
	attrs := []SchemaAttr{{Name: "version", ProtoName: "current_version", Optional: true}}
	fields := map[string]FieldConfig{"current_version": {Rename: "version", ExpandProtoName: "target_version"}}
	contract := &MaskContract{TopLevel: map[string]bool{"target_version": true}, WarnOnly: true}
	diags := NewDiagnostics(nil)
	deriveMaskContractRequiresReplace(attrs, fields, contract, &mergeCtx{resourceLabel: "Thing", diags: diags})
	if got := rendered(diags); len(got) != 0 {
		t.Fatalf("the write-shape name is in the contract, want no warning, got %v", got)
	}
}

// A rename onto a name another yaml key already holds resolves to the entry
// keyed by the attribute's own proto name.
func TestEntryFor_RenameOntoAnotherKey(t *testing.T) {
	fields := map[string]FieldConfig{
		"foo":    {Exclude: true},
		"foo_v2": {Rename: "foo"},
	}
	fc := entryFor(fields, &SchemaAttr{Name: "foo", ProtoName: "foo_v2"})
	if fc == nil || fc.Rename != "foo" {
		t.Fatalf("want the foo_v2 entry, got %+v", fc)
	}
}

// from_proto backs a synthetic attribute; on a proto-backed one it would give
// the attribute two payload names.
func TestMerge_FromProtoOnProtoBackedEntry_Errors(t *testing.T) {
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{
		{Name: "state", Kind: KindString, Cardinality: "singular"},
		{Name: "desired_state", Kind: KindString, Cardinality: "singular"},
	}}
	yes := true
	cfg := &Config{Fields: map[string]FieldConfig{
		"state":         {Optional: &yes, FromProto: "desired_state"},
		"desired_state": {Optional: &yes},
	}}
	collected(t, cfg)
	_, _, _, errs := Merge(proto, cfg, "resource", nil)
	for _, e := range errs {
		if strings.Contains(e.Error(), "from_proto") && strings.Contains(e.Error(), "state") {
			return
		}
	}
	t.Fatalf("want a from_proto error for the proto-backed entry, got %v", errs)
}

func renamedContainerFixture(child FieldConfig) (*ProtoMessage, *Config) {
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{{
		Name: "cloudprovider", Kind: KindMessage, Cardinality: "singular",
		Nested: &ProtoMessage{Name: "Provider", Fields: []ProtoField{
			{Name: "value", Kind: KindString, Cardinality: "singular"},
		}},
	}}}
	yes := true
	cfg := &Config{Fields: map[string]FieldConfig{
		"cloudprovider": {Rename: "cloud_provider", Optional: &yes, Fields: map[string]FieldConfig{"value": child}},
	}}
	return proto, cfg
}

// An updatable_out_of_band child of a renamed container is exempt from the
// settable-but-unaccepted check.
func TestMerge_OutOfBandChildUnderRenamedContainer_Passes(t *testing.T) {
	yes := true
	proto, cfg := renamedContainerFixture(FieldConfig{Optional: &yes, UpdatableOutOfBand: true})
	cfg.SetWriteShapeIndex(&WriteShapeIndex{
		create:    map[string]bool{"cloudprovider": true},
		update:    map[string]bool{"cloudprovider": true},
		hasCreate: true,
		hasUpdate: true,
	})
	collected(t, cfg)
	_, _, _, errs := Merge(proto, cfg, "resource", nil)
	if len(errs) != 0 {
		t.Fatalf("the side RPC writes the child, want no error, got %v", errs)
	}
}

// A secret under a renamed container gets its carry-over block.
func TestPlanNestedPreserveBlocks_RenamedContainer(t *testing.T) {
	proto, cfg := renamedContainerFixture(FieldConfig{Sensitive: true})
	attrs := []SchemaAttr{{
		Name: "cloud_provider", ProtoName: "cloudprovider", AttrType: AttrTypeSingleNested,
		NestedAttrs: []SchemaAttr{{Name: "value", ProtoName: "value", AttrType: AttrTypeString, Sensitive: true}},
	}}
	_ = proto
	var data ConversionData
	if err := planNestedPreserveBlocks(attrs, cfg, "", &data); err != nil {
		t.Fatal(err)
	}
	if len(data.NestedPreserveBlocks) != 1 {
		t.Fatalf("want one carry-over block for cloud_provider.value, got %d", len(data.NestedPreserveBlocks))
	}
}
