// Copyright 2023 Redpanda Data, Inc.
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
	"path/filepath"
	"strings"
	"testing"

	bufvalidate "buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"google.golang.org/protobuf/proto"
)

func fieldRulesRequired() *bufvalidate.FieldRules {
	return &bufvalidate.FieldRules{Required: proto.Bool(true)}
}

func fieldRulesStringLen(lo, hi uint64) *bufvalidate.FieldRules {
	return &bufvalidate.FieldRules{
		Type: &bufvalidate.FieldRules_String_{
			String_: &bufvalidate.StringRules{
				MinLen: proto.Uint64(lo),
				MaxLen: proto.Uint64(hi),
			},
		},
	}
}

func protoWithRules() *ProtoMessage {
	return &ProtoMessage{
		Name: "Foo",
		Fields: []ProtoField{
			{Name: "must_have", Kind: KindString, Cardinality: "singular", ValidateRules: fieldRulesRequired()},
			{Name: "bounded", Kind: KindString, Cardinality: "singular", ValidateRules: fieldRulesStringLen(1, 64)},
			{Name: "freeform", Kind: KindString, Cardinality: "singular"},
		},
	}
}

// TestProtoValidators_SkipProtoValidationField: per-field opt-out from
// proto-validate cross-check. Yaml sets optional: true on a proto-required
// field WITH skip_proto_validation: true; the field stays Optional and no
// drift error is raised. Without the skip, the merge errors (covered by
// TestDeriveValidators_OptionalOverrideErrors below).
func TestProtoValidators_SkipProtoValidationField(t *testing.T) {
	tru := true
	cfg := &Config{
		API: &APIConfig{},
		Fields: map[string]FieldConfig{
			"must_have": {Optional: &tru, SkipProtoValidation: true},
		},
	}
	attrs, _, _, errs := Merge(protoWithRules(), cfg, "resource", nil)
	if len(errs) > 0 {
		t.Fatalf("skip_proto_validation should suppress drift error; got %v", errs)
	}
	mh := findAttrNamed(attrs, "must_have")
	if mh == nil {
		t.Fatal("must_have missing")
	}
	if mh.Required {
		t.Error("must_have should NOT be Required when yaml explicitly opts out via skip_proto_validation")
	}
	if !mh.Optional {
		t.Error("must_have should be Optional per yaml override")
	}
}

// TestDeriveValidators_Propagation: opt-in flips a required field to TF
// Required, and appends string-length summary to the bounded field's
// description.
func TestDeriveValidators_Propagation(t *testing.T) {
	cfg := &Config{
		API: &APIConfig{},
	}
	idx := newWriteShapeIndex()
	idx.addPayload(protoWithRules(), protoWithRules(), false)
	cfg.SetWriteShapeIndex(idx)
	attrs, _, _, errs := Merge(protoWithRules(), cfg, "resource", nil)
	if len(errs) > 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	mh := findAttrNamed(attrs, "must_have")
	if mh == nil {
		t.Fatal("must_have missing")
	}
	if !mh.Required {
		t.Error("must_have should be Required from the create payload's (buf.validate).required")
	}
	if mh.Optional {
		t.Error("must_have should not be Optional when proto says required")
	}
	b := findAttrNamed(attrs, "bounded")
	if b == nil {
		t.Fatal("bounded missing")
	}
	if !strings.Contains(b.Description, "Length must be between 1 and 64.") {
		t.Errorf("bounded description should carry string-length summary; got: %q", b.Description)
	}
}

// TestDeriveValidators_DatasourceSkipsRequired: datasources have every field
// computed; the propagation logic must not flip them to Required, since the
// API doesn't accept input from a datasource.
func TestDeriveValidators_DatasourceSkipsRequired(t *testing.T) {
	cfg := &Config{
		ComputedDefault: true,
		API:             &APIConfig{},
	}
	idx := newWriteShapeIndex()
	idx.addPayload(protoWithRules(), protoWithRules(), false)
	cfg.SetWriteShapeIndex(idx)
	attrs, _, _, errs := Merge(protoWithRules(), cfg, "datasource", nil)
	if len(errs) > 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	mh := findAttrNamed(attrs, "must_have")
	if mh == nil {
		t.Fatal("must_have missing")
	}
	if mh.Required {
		t.Error("datasource: must_have must NOT be Required from proto")
	}
	if !mh.Computed {
		t.Error("datasource: must_have should remain Computed")
	}
}

// TestDeriveValidators_ComputedOverrideAllowed: when yaml explicitly marks a
// required field as computed_only (server populates it), no conflict; the
// override is the legitimate way to reconcile required + server-populated.
func TestDeriveValidators_ComputedOverrideAllowed(t *testing.T) {
	cfg := &Config{
		API: &APIConfig{},
		Fields: map[string]FieldConfig{
			"must_have": {ComputedOnly: true},
		},
	}
	_, _, _, errs := Merge(protoWithRules(), cfg, "resource", nil)
	if len(errs) > 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
}

// TestDeriveValidators_OptionalOverrideErrors: yaml that explicitly sets
// `optional: true` on a buf.validate-required field is a drift error: it
// hides the proto signal under a stale yaml override.
func TestDeriveValidators_OptionalOverrideErrors(t *testing.T) {
	tru := true
	cfg := &Config{
		API: &APIConfig{},
		Fields: map[string]FieldConfig{
			"must_have": {Optional: &tru},
		},
	}
	_, _, _, errs := Merge(protoWithRules(), cfg, "resource", nil)
	if len(errs) == 0 {
		t.Fatal("expected drift error for explicit optional: true override on a buf.validate-required field")
	}
	if !containsErr(errs, "must_have") {
		t.Errorf("error should name the conflicting field; got %v", errs)
	}
}

// TestConstraintSummary_StringPattern locks pattern + length rendering.
func TestConstraintSummary_StringPattern(t *testing.T) {
	rules := &bufvalidate.FieldRules{
		Type: &bufvalidate.FieldRules_String_{
			String_: &bufvalidate.StringRules{
				MinLen:  proto.Uint64(3),
				MaxLen:  proto.Uint64(3),
				Pattern: proto.String("^[a-z]{3}$"),
			},
		},
	}
	got := constraintSummary(rules, "foo.bar", nil)
	if !strings.Contains(got, "Length must be exactly 3.") {
		t.Errorf("missing length-exactly summary; got %q", got)
	}
	if !strings.Contains(got, "Must match pattern `^[a-z]{3}$`.") {
		t.Errorf("missing pattern summary; got %q", got)
	}
}

// TestConstraintSummary_OnlyRequired returns empty because Required surfaces
// via the Required flag, not the description.
func TestConstraintSummary_OnlyRequired(t *testing.T) {
	if got := constraintSummary(fieldRulesRequired(), "foo.bar", nil); got != "" {
		t.Errorf("only-required rules should produce empty summary; got %q", got)
	}
}

// TestDeriveValidators_AppendsToExistingDescription pins the
// enrichment-vs-replacement contract: when a description is already present
// (here from the shared commonDescriptions table via the `password` name),
// the constraint summary must append. Without this guarantee the table text
// gets replaced by the bare summary, losing context.
func TestDeriveValidators_AppendsToExistingDescription(t *testing.T) {
	proto := &ProtoMessage{
		Name: "Foo",
		Fields: []ProtoField{
			{
				Name: "password", Kind: KindString, Cardinality: "singular",
				ValidateRules: fieldRulesStringLen(1, 64),
			},
		},
	}
	cfg := &Config{API: &APIConfig{}, Fields: map[string]FieldConfig{"password": {Sensitive: true}}}
	attrs, _, _, errs := Merge(proto, cfg, "resource", nil)
	if len(errs) > 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	b := findAttrNamed(attrs, "password")
	if b == nil {
		t.Fatal("password missing")
	}
	if !strings.Contains(b.Description, commonDescriptions["password"]) {
		t.Errorf("description should preserve table text; got %q", b.Description)
	}
	if !strings.Contains(b.Description, "Length must be between 1 and 64.") {
		t.Errorf("description should append constraint summary; got %q", b.Description)
	}
}

// TestConstraintSummary_Int32Range exercises the numeric adapter.
func TestConstraintSummary_Int32Range(t *testing.T) {
	rules := &bufvalidate.FieldRules{
		Type: &bufvalidate.FieldRules_Int32{
			Int32: &bufvalidate.Int32Rules{
				GreaterThan: &bufvalidate.Int32Rules_Gte{Gte: 1},
				LessThan:    &bufvalidate.Int32Rules_Lte{Lte: 99},
			},
		},
	}
	if got := constraintSummary(rules, "foo", nil); !strings.Contains(got, "Must be between 1 and 99 (inclusive).") {
		t.Errorf("int32 range summary: got %q", got)
	}
}

// TestConstraintSummary_MixedBounds exercises gte+lt and gt+lte combinations.
func TestConstraintSummary_MixedBounds(t *testing.T) {
	cases := []struct {
		name  string
		rules *bufvalidate.FieldRules
		want  string
	}{
		{
			name: "gte+lt",
			rules: &bufvalidate.FieldRules{
				Type: &bufvalidate.FieldRules_Int32{
					Int32: &bufvalidate.Int32Rules{
						GreaterThan: &bufvalidate.Int32Rules_Gte{Gte: 1},
						LessThan:    &bufvalidate.Int32Rules_Lt{Lt: 100},
					},
				},
			},
			want: "Must be at least 1 and less than 100.",
		},
		{
			name: "gt+lte",
			rules: &bufvalidate.FieldRules{
				Type: &bufvalidate.FieldRules_Int32{
					Int32: &bufvalidate.Int32Rules{
						GreaterThan: &bufvalidate.Int32Rules_Gt{Gt: 0},
						LessThan:    &bufvalidate.Int32Rules_Lte{Lte: 99},
					},
				},
			},
			want: "Must be greater than 0 and at most 99.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := constraintSummary(tc.rules, "foo", nil)
			if !strings.Contains(got, tc.want) {
				t.Errorf("mixed bounds summary: want %q in %q", tc.want, got)
			}
		})
	}
}

func fieldRulesRepeated(minItems, maxItems uint64, unique bool) *bufvalidate.FieldRules {
	r := &bufvalidate.RepeatedRules{}
	if minItems > 0 {
		r.MinItems = proto.Uint64(minItems)
	}
	if maxItems > 0 {
		r.MaxItems = proto.Uint64(maxItems)
	}
	if unique {
		r.Unique = proto.Bool(unique)
	}
	return &bufvalidate.FieldRules{
		Type: &bufvalidate.FieldRules_Repeated{Repeated: r},
	}
}

func protoWithRepeatedRules() *ProtoMessage {
	return &ProtoMessage{
		Name: "Foo",
		Fields: []ProtoField{
			{Name: "regions", Kind: KindString, Cardinality: KindRepeated, ValidateRules: fieldRulesRepeated(0, 50, true)},
			{Name: "zones", Kind: KindString, Cardinality: KindRepeated, ValidateRules: fieldRulesRepeated(1, 1, false)},
			{Name: "free", Kind: KindString, Cardinality: KindRepeated},
		},
	}
}

// TestDeriveValidators_RepeatedRules: buf.validate repeated rules become
// plan-time list validators: max_items → SizeAtMost, min_items → SizeAtLeast,
// unique → UniqueValues. Without these the rules only surface through
// rpvalidate, which defers whenever the config has unknowns.
func TestDeriveValidators_RepeatedRules(t *testing.T) {
	cfg := &Config{API: &APIConfig{}}
	attrs, _, _, errs := Merge(protoWithRepeatedRules(), declareLifecycle(protoWithRepeatedRules(), cfg), "resource", nil)
	if len(errs) > 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	r := findAttrNamed(attrs, "regions")
	if r == nil {
		t.Fatal("regions missing")
	}
	want := "[]validator.List{listvalidator.SizeAtMost(50), listvalidator.UniqueValues()}"
	if r.Validators != want {
		t.Errorf("regions validators: got %q, want %q", r.Validators, want)
	}
	z := findAttrNamed(attrs, "zones")
	if z == nil {
		t.Fatal("zones missing")
	}
	want = "[]validator.List{listvalidator.SizeAtLeast(1), listvalidator.SizeAtMost(1)}"
	if z.Validators != want {
		t.Errorf("zones validators: got %q, want %q", z.Validators, want)
	}
	f := findAttrNamed(attrs, "free")
	if f == nil {
		t.Fatal("free missing")
	}
	if f.Validators != "" {
		t.Errorf("free should have no validators; got %q", f.Validators)
	}
}

// TestDeriveValidators_RepeatedRulesDatasource: datasources are read-only;
// no list validators are derived.
func TestDeriveValidators_RepeatedRulesDatasource(t *testing.T) {
	cfg := &Config{ComputedDefault: true, API: &APIConfig{}}
	attrs, _, _, errs := Merge(protoWithRepeatedRules(), cfg, "datasource", nil)
	if len(errs) > 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	if r := findAttrNamed(attrs, "regions"); r == nil || r.Validators != "" {
		t.Errorf("datasource regions should have no validators; got %v", r)
	}
}

// TestDeriveValidators_RepeatedRulesComputedOnly: a server-populated list
// takes no input, so derived validators are pointless noise.
func TestDeriveValidators_RepeatedRulesComputedOnly(t *testing.T) {
	cfg := &Config{
		API:    &APIConfig{},
		Fields: map[string]FieldConfig{"regions": {ComputedOnly: true}},
	}
	attrs, _, _, errs := Merge(protoWithRepeatedRules(), declareLifecycle(protoWithRepeatedRules(), cfg), "resource", nil)
	if len(errs) > 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	if r := findAttrNamed(attrs, "regions"); r == nil || r.Validators != "" {
		t.Errorf("computed_only regions should have no validators; got %v", r)
	}
}

// TestDeriveValidators_RepeatedRulesMergeWithYaml: yaml-named validators and
// derived rules compose via append, neither replacing the other.
func TestDeriveValidators_RepeatedRulesMergeWithYaml(t *testing.T) {
	cfg := &Config{
		API: &APIConfig{},
		Fields: map[string]FieldConfig{
			"regions": {Validator: "AWSZoneIDValidator"},
		},
	}
	attrs, _, _, errs := Merge(protoWithRepeatedRules(), declareLifecycle(protoWithRepeatedRules(), cfg), "resource", nil)
	if len(errs) > 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	r := findAttrNamed(attrs, "regions")
	if r == nil {
		t.Fatal("regions missing")
	}
	if !strings.HasPrefix(r.Validators, "append(") {
		t.Errorf("merged validators should append to yaml-resolved slice; got %q", r.Validators)
	}
	for _, want := range []string{"listvalidator.SizeAtMost(50)", "listvalidator.UniqueValues()"} {
		if !strings.Contains(r.Validators, want) {
			t.Errorf("merged validators missing %s; got %q", want, r.Validators)
		}
	}
}

// TestSchemaYAMLValidatorsResolveAgainstRepo sweeps every schema yaml under
// redpanda/resources and resolves each validator: reference against the
// registry, so an unknown or malformed validator name fails `task test:unit`
// instead of surfacing only at the next `task generate:models`.
func TestSchemaYAMLValidatorsResolveAgainstRepo(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "redpanda", "resources", "*", "schema*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no schema yamls found; the sweep would be vacuous")
	}

	seen := 0
	var walk func(t *testing.T, yamlPath, fieldPath string, fc FieldConfig)
	walk = func(t *testing.T, yamlPath, fieldPath string, fc FieldConfig) {
		for _, name := range fc.ValidatorNames() {
			seen++
			if _, _, _, err := resolveValidator(name, fieldPath, ""); err != nil {
				t.Errorf("%s: field %q: %v", yamlPath, fieldPath, err)
			}
		}
		for child, cfc := range fc.Fields {
			walk(t, yamlPath, fieldPath+"."+child, cfc)
		}
	}

	for _, p := range paths {
		cfg, err := LoadConfig(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		for name, fc := range cfg.Fields {
			walk(t, p, name, fc)
		}
	}

	if seen == 0 {
		t.Fatal("no validator references found across schema yamls; the sweep would be vacuous")
	}

	if _, _, _, err := resolveValidator("DefinitelyUnknownValidator", "x", ""); err == nil {
		t.Fatal("resolveValidator accepted an unknown name; the sweep cannot detect anything")
	}
}

// TestDeriveFoldLeafValidators pins that the required string leaf of a block
// whose all-empty echo folds to null refuses "", so a configured empty leaf
// fails at plan instead of as an inconsistent result after apply. A block
// that does not fold keeps its leaf as is.
func TestDeriveFoldLeafValidators(t *testing.T) {
	leaf := func(required bool) []SchemaAttr {
		return []SchemaAttr{{Name: "arn", ProtoName: "arn", AttrType: AttrTypeString, Required: required, Optional: !required}}
	}
	block := func(name string, optional bool, leaves []SchemaAttr) SchemaAttr {
		return SchemaAttr{Name: name, ProtoName: name, AttrType: AttrTypeSingleNested, Optional: optional, Computed: !optional, NestedAttrs: leaves}
	}
	msg := func(name string, fields ...ProtoField) *ProtoField {
		return &ProtoField{Name: name, Kind: KindMessage, Cardinality: "singular", Nested: &ProtoMessage{Name: name, Fields: fields}}
	}
	arn := ProtoField{Name: "arn", Kind: KindString, Cardinality: "singular"}
	attrs := []SchemaAttr{
		block("folds", true, leaf(true)),
		block("open_leaf", true, leaf(false)),
		block("server_owned", false, leaf(true)),
		{Name: "wrapper", ProtoName: "wrapper", AttrType: AttrTypeSingleNested, Optional: true, NestedAttrs: []SchemaAttr{block("nested_folds", true, leaf(true))}},
	}
	proto := &ProtoMessage{Name: "Root", Fields: []ProtoField{
		*msg("folds", arn), *msg("open_leaf", arn), *msg("server_owned", arn),
		{Name: "wrapper", Kind: KindMessage, Cardinality: "singular", Nested: &ProtoMessage{Name: "Wrapper", Fields: []ProtoField{*msg("nested_folds", arn)}}},
	}}
	deriveFoldLeafValidators(attrs, proto, nil, "")

	const want = "stringvalidator.LengthAtLeast(1)"
	if got := attrs[0].NestedAttrs[0].Validators; !strings.Contains(got, want) {
		t.Errorf("folding block leaf validators = %q, want %q", got, want)
	}
	if got := attrs[3].NestedAttrs[0].NestedAttrs[0].Validators; !strings.Contains(got, want) {
		t.Errorf("nested folding block leaf validators = %q, want %q", got, want)
	}
	for _, i := range []int{1, 2} {
		if got := attrs[i].NestedAttrs[0].Validators; got != "" {
			t.Errorf("%s leaf validators = %q, want none", attrs[i].Name, got)
		}
	}
	if got := attrs[0].Validators; got != "" {
		t.Errorf("block itself gained validators: %q", got)
	}
}
