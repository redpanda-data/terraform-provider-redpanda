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

// entryFor returns the yaml entry that configures an attribute. Yaml is keyed
// by proto field name, so a proto-backed attribute resolves by ProtoName: a
// rename may reuse a name another key holds. A synthetic attribute has no
// proto name and resolves by its own.
func entryFor(fields map[string]FieldConfig, a *SchemaAttr) *FieldConfig {
	if fields == nil {
		return nil
	}
	key := a.ProtoName
	if key == "" {
		key = a.Name
	}
	if fc, ok := fields[key]; ok {
		return &fc
	}
	return nil
}

// writeKey is the name an attribute carries on the create and update
// payloads: its proto name, a synthetic attribute's from_proto, or
// expand_proto_name when the write shape names the field differently.
func writeKey(a *SchemaAttr, fc *FieldConfig) string {
	key := a.ProtoName
	if fc != nil {
		if key == "" {
			key = fc.FromProto
		}
		if fc.ExpandProtoName != "" {
			key = fc.ExpandProtoName
		}
	}
	if key == "" {
		key = a.Name
	}
	return key
}

// EntryWriteKey is writeKey for a caller that holds a top-level yaml entry and
// its key, before attributes exist. The two agree because the merge rejects
// from_proto on a proto-backed entry.
func EntryWriteKey(name string, fc *FieldConfig) string {
	if fc == nil {
		return name
	}
	if fc.ExpandProtoName != "" {
		return fc.ExpandProtoName
	}
	if fc.FromProto != "" {
		return fc.FromProto
	}
	return name
}
