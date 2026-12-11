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

func TestExtractMessage_FieldBehaviors(t *testing.T) {
	src := strings.TrimSpace(`
syntax = "proto3";
package test;
import "google/api/field_behavior.proto";
message Engine {
  string url = 1 [
    (google.api.field_behavior) = IMMUTABLE,
    (google.api.field_behavior) = OUTPUT_ONLY
  ];
  string name = 2 [(google.api.field_behavior) = REQUIRED];
  string secret = 3 [(google.api.field_behavior) = INPUT_ONLY];
  string note = 4 [(google.api.field_behavior) = OPTIONAL];
  int32 replicas = 5;
}
`)
	msg := compileInMemory(t, src, "Engine")
	want := map[string]FieldBehavior{
		"url":      BehaviorImmutable | BehaviorOutputOnly,
		"name":     BehaviorRequired,
		"secret":   BehaviorInputOnly,
		"note":     0,
		"replicas": 0,
	}
	for name, w := range want {
		f := msg.FindField(name)
		if f == nil {
			t.Fatalf("field %q not found", name)
		}
		if f.Behavior != w {
			t.Errorf("field %q: Behavior = %v, want %v", name, f.Behavior, w)
		}
	}
}

func behaviorPayload() *ProtoMessage {
	creds := &ProtoMessage{Name: "Creds", GoName: "Creds", Fields: []ProtoField{
		{Name: "token", Kind: KindString, Cardinality: "singular"},
		{Name: "user", Kind: KindString, Cardinality: "singular", Behavior: BehaviorRequired},
	}}
	return &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "name", Kind: KindString, Cardinality: "singular", Behavior: BehaviorRequired},
		{Name: "zone", Kind: KindString, Cardinality: "singular", Behavior: BehaviorImmutable},
		{Name: "creds", Kind: KindMessage, Cardinality: "singular", Nested: creds, Behavior: BehaviorInputOnly},
		{Name: "update_mask", Kind: KindMessage, Cardinality: "singular", Nested: &ProtoMessage{Name: fieldMaskMessage}, Behavior: BehaviorOutputOnly},
	}}
}

// One walk records every behaviour per path. A marking that says how the
// whole value travels reaches the fields below it; REQUIRED does not.
func TestWriteShapeIndex_RecordsEveryBehavior(t *testing.T) {
	idx := newWriteShapeIndex()
	idx.addPayload(&ProtoMessage{Name: "Thing"}, behaviorPayload(), false)

	want := map[string]FieldBehavior{
		"name":        BehaviorRequired,
		"zone":        BehaviorImmutable,
		"creds":       BehaviorInputOnly,
		"creds.token": BehaviorInputOnly,
		"creds.user":  BehaviorInputOnly | BehaviorRequired,
		"update_mask": 0,
		"absent":      0,
	}
	for path, w := range want {
		if got := idx.CreateBehavior(path); got != w {
			t.Errorf("CreateBehavior(%q) = %v, want %v", path, got, w)
		}
	}
	if idx.UpdateBehavior("name") != 0 {
		t.Error("no update payload was indexed, so it reports no behaviour")
	}
	if idx.Settable("update_mask") {
		t.Error("a field mask is not a settable path")
	}
}

// The request's nested pointer can be a stub with no fields; every consumer
// gets the message the lookup materializes.
func stubbedPayloadLookup() (ProtoLookup, *RPCConfig) {
	full := &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate", Fields: []ProtoField{
		{Name: "name", Kind: KindString, Cardinality: "singular", ValidateRules: fieldRulesStringLen(1, 10)},
	}}
	req := &ProtoMessage{Name: "CreateThingRequest", GoName: "CreateThingRequest", Fields: []ProtoField{
		{Name: "thing", Kind: KindMessage, Cardinality: "singular", Nested: &ProtoMessage{Name: "ThingCreate", GoName: "ThingCreate"}},
	}}
	lookup := func(name string) (*ProtoMessage, error) {
		switch name {
		case "CreateThingRequest":
			return req, nil
		case "ThingCreate":
			return full, nil
		}
		return nil, nil
	}
	return lookup, &RPCConfig{RPC: "CreateThing", Request: "CreateThingRequest"}
}

func TestResolvePayload_StubbedNestedPointer(t *testing.T) {
	lookup, rpc := stubbedPayloadLookup()
	ref := resolvePayload(rpc, lookup)
	if ref.Field != "thing" {
		t.Errorf("Field = %q, want thing", ref.Field)
	}
	if ref.Message == nil || len(ref.Message.Fields) != 1 {
		t.Fatalf("want the materialized payload, got %+v", ref.Message)
	}
	if rpc.PayloadField != "" || rpc.PayloadType != "" {
		t.Error("resolving must not write the inferred payload into the config")
	}
}

func TestBridgeWriteShapeRules_StubbedNestedPointer(t *testing.T) {
	lookup, rpc := stubbedPayloadLookup()
	read := &ProtoMessage{Name: "Thing", GoName: "Thing", Fields: []ProtoField{
		{Name: "name", Kind: KindString, Cardinality: "singular"},
	}}
	cfg := &Config{API: &APIConfig{Create: rpc}}
	collected(t, cfg)
	if err := BridgeWriteShapeRules(read, cfg, "resource", lookup); err != nil {
		t.Fatal(err)
	}
	if read.FindField("name").ValidateRules == nil {
		t.Fatal("the payload's rule on name is bridged from the materialized message")
	}
}

func TestResolvePayload_FlatRequest(t *testing.T) {
	req := &ProtoMessage{Name: "CreateTopicRequest", GoName: "CreateTopicRequest", Fields: []ProtoField{
		{Name: "name", Kind: KindString, Cardinality: "singular"},
	}}
	lookup := func(string) (*ProtoMessage, error) { return req, nil }
	ref := resolvePayload(&RPCConfig{RPC: "CreateTopic", Request: "CreateTopicRequest"}, lookup)
	if ref.Field != "" || ref.Message != req {
		t.Fatalf("a request with no wrapped payload is its own payload, got %+v", ref)
	}
}

func payloadPaths(msg *ProtoMessage, out map[string]bool) {
	walkPayload(msg, func(path string, _ *ProtoField, _ FieldBehavior) { out[path] = true })
}
