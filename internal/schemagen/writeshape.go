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

import "strings"

// maxWriteShapeDepth backstops the payload walk; the seen set breaks true cycles.
const maxWriteShapeDepth = 12

// WriteShapeIndex records the dotted paths a resource's create and update
// payload messages expose.
//
// Settable and Updatable are not interchangeable: region and zones are on the
// create shape but not the update shape: user input that requires replacement
// to change.
type WriteShapeIndex struct {
	create map[string]bool
	update map[string]bool
	// sharedCreate/sharedUpdate hold paths whose message type is identical on
	// the read shape and that payload. Diffing says nothing there, since every field
	// is trivially present. The two are tracked separately because a subtree can
	// be shared with create and still diverge on update: cluster's
	// customer_managed_resources is CustomerManagedResources on both read and
	// create, but CustomerManagedResourcesUpdate on update.
	sharedCreate map[string]bool
	sharedUpdate map[string]bool
	// hasCreate/hasUpdate record whether each payload resolved at all. Without
	// one, "absent from that shape" means unknown, not server-owned.
	hasCreate bool
	hasUpdate bool
	// behaviorCreate/behaviorUpdate hold, per payload path, the field_behavior
	// values that payload's own message states on the field or passes down
	// from a marked field above it.
	behaviorCreate map[string]FieldBehavior
	behaviorUpdate map[string]FieldBehavior
	// requiredCreate holds the create paths a buf.validate rule requires.
	requiredCreate map[string]bool
}

func newWriteShapeIndex() *WriteShapeIndex {
	return &WriteShapeIndex{
		create:         map[string]bool{},
		update:         map[string]bool{},
		sharedCreate:   map[string]bool{},
		sharedUpdate:   map[string]bool{},
		behaviorCreate: map[string]FieldBehavior{},
		behaviorUpdate: map[string]FieldBehavior{},
		requiredCreate: map[string]bool{},
	}
}

// addPayload indexes one resolved write payload against the read shape.
func (i *WriteShapeIndex) addPayload(read, payload *ProtoMessage, isUpdate bool) {
	out, shared, behaviors := i.create, i.sharedCreate, i.behaviorCreate
	if isUpdate {
		out, shared, behaviors = i.update, i.sharedUpdate, i.behaviorUpdate
		i.hasUpdate = true
	} else {
		i.hasCreate = true
	}
	walkPayload(payload, func(path string, f *ProtoField, behavior FieldBehavior) {
		out[path] = true
		if !isUpdate && f.ValidateRules.GetRequired() {
			i.requiredCreate[path] = true
		}
		if behavior != 0 {
			behaviors[path] = behavior
		}
	})
	markSharedSubtrees(read, payload, "", shared, map[string]bool{}, 0)
}

// walkPayload visits every field path of a write payload once, with the
// field_behavior values in force there: the field's own and the inherited
// ones from every field above it. A field mask is addressing, not data, and
// is not visited. A message already on the current branch is not re-entered.
func walkPayload(msg *ProtoMessage, visit func(path string, f *ProtoField, behavior FieldBehavior)) {
	seen := map[string]bool{}
	var walk func(msg *ProtoMessage, prefix string, inherited FieldBehavior, depth int)
	walk = func(msg *ProtoMessage, prefix string, inherited FieldBehavior, depth int) {
		if msg == nil || depth > maxWriteShapeDepth {
			return
		}
		key := msg.identityKey()
		if key == "" {
			key = msg.Name
		}
		if seen[key] {
			return
		}
		seen[key] = true
		defer delete(seen, key)

		for i := range msg.Fields {
			f := &msg.Fields[i]
			if f.Kind == KindMessage && f.Nested != nil && f.Nested.Name == fieldMaskMessage {
				continue
			}
			path := joinPath(prefix, f.Name)
			behavior := f.Behavior | inherited
			visit(path, f, behavior)
			if f.Nested != nil {
				walk(f.Nested, path, behavior&behaviorsInherited, depth+1)
			}
		}
	}
	walk(msg, "", 0, 0)
}

// CreateBehavior returns the field_behavior values the create payload puts
// on path, zero when it does not carry the path.
func (i *WriteShapeIndex) CreateBehavior(path string) FieldBehavior {
	if i == nil {
		return 0
	}
	return i.behaviorCreate[path]
}

// CreateRequired reports whether the create payload demands a value at path:
// a REQUIRED field_behavior or a buf.validate required rule on the payload
// field. A path the payload also marks OUTPUT_ONLY is the server's to fill.
func (i *WriteShapeIndex) CreateRequired(path string) bool {
	if i == nil || i.behaviorCreate[path].Has(BehaviorOutputOnly) {
		return false
	}
	return i.requiredCreate[path] || i.behaviorCreate[path].Has(BehaviorRequired)
}

// UpdateBehavior is CreateBehavior for the update payload.
func (i *WriteShapeIndex) UpdateBehavior(path string) FieldBehavior {
	if i == nil {
		return 0
	}
	return i.behaviorUpdate[path]
}

// OutputOnly reports whether every write payload that carries path marks it,
// or a field above it, OUTPUT_ONLY. Only the payload's own message is read. A
// marking on the read message describes the echo and says nothing about
// whether the payload field is writable: cloudv2 marks Cluster.http_proxy
// OUTPUT_ONLY while ClusterCreate.http_proxy is settable.
func (i *WriteShapeIndex) OutputOnly(path string) bool {
	if i == nil || (!i.create[path] && !i.update[path]) {
		return false
	}
	if i.create[path] && !i.behaviorCreate[path].Has(BehaviorOutputOnly) {
		return false
	}
	return !i.update[path] || i.behaviorUpdate[path].Has(BehaviorOutputOnly)
}

// ServerOwned reports whether the API accepts no value for path: no write
// payload carries it, or every payload that does marks it OUTPUT_ONLY. It is
// false while no create payload has resolved, since absence then means
// unknown.
func (i *WriteShapeIndex) ServerOwned(path string) bool {
	if i == nil || !i.hasCreate {
		return false
	}
	return !i.Settable(path) || i.OutputOnly(path)
}

// SettableAuthoritative reports whether diffing can decide Settable for path.
// It cannot when the create payload shares the read type: Settable is then
// trivially true for every field.
func (i *WriteShapeIndex) SettableAuthoritative(path string) bool {
	return i != nil && i.hasCreate && !sharedAtOrAbove(i.sharedCreate, path)
}

// UpdatableAuthoritative reports whether diffing can decide Updatable for path.
func (i *WriteShapeIndex) UpdatableAuthoritative(path string) bool {
	return i != nil && i.hasUpdate && !sharedAtOrAbove(i.sharedUpdate, path)
}

func sharedAtOrAbove(shared map[string]bool, path string) bool {
	for p := path; p != ""; {
		if shared[p] {
			return true
		}
		idx := strings.LastIndex(p, ".")
		if idx < 0 {
			break
		}
		p = p[:idx]
	}
	return false
}

// Settable reports whether path appears on either write shape. Drives
// Optional vs Computed.
func (i *WriteShapeIndex) Settable(path string) bool {
	if i == nil {
		return false
	}
	return i.create[path] || i.update[path]
}

// Updatable reports whether the update payload accepts path: it carries the
// path and does not mark it OUTPUT_ONLY. Drives RequiresReplace.
func (i *WriteShapeIndex) Updatable(path string) bool {
	if i == nil {
		return false
	}
	return i.update[path] && !i.behaviorUpdate[path].Has(BehaviorOutputOnly)
}

// Known reports whether any write shape resolved. Callers must not read
// "absent from the index" as "server-owned" when it did not.
func (i *WriteShapeIndex) Known() bool {
	return i != nil && (len(i.create) > 0 || len(i.update) > 0)
}

// HasCreate reports whether a create payload resolved.
func (i *WriteShapeIndex) HasCreate() bool { return i != nil && i.hasCreate }

// HasUpdate reports whether an update payload resolved.
func (i *WriteShapeIndex) HasUpdate() bool { return i != nil && i.hasUpdate }

// TopLevelUpdatePaths returns the paths with no parent that the update payload
// accepts, the granularity the update-mask contract works at.
func (i *WriteShapeIndex) TopLevelUpdatePaths() map[string]bool {
	out := map[string]bool{}
	if i == nil {
		return out
	}
	for p := range i.update {
		if !strings.Contains(p, ".") && !i.behaviorUpdate[p].Has(BehaviorOutputOnly) {
			out[p] = true
		}
	}
	return out
}

// UpdatePaths returns the update-shape path set, for the mask contract.
func (i *WriteShapeIndex) UpdatePaths() map[string]bool {
	if i == nil {
		return nil
	}
	out := make(map[string]bool, len(i.update))
	for k, v := range i.update {
		out[k] = v
	}
	return out
}

// BuildWriteShapeIndex records every dotted path the create and update
// payloads expose.
func BuildWriteShapeIndex(read *ProtoMessage, cfg *Config, lookup ProtoLookup) *WriteShapeIndex {
	idx := newWriteShapeIndex()
	if cfg == nil || cfg.API == nil || lookup == nil {
		return idx
	}
	for _, rpc := range []*RPCConfig{cfg.API.Create, cfg.API.Update} {
		msg := resolvePayload(rpc, lookup).Message
		if msg == nil {
			continue
		}
		idx.addPayload(read, msg, rpc == cfg.API.Update)
	}
	return idx
}

// markSharedSubtrees records paths where the read and write shapes reference
// the same message type, so the fields below carry no diffing signal.
func markSharedSubtrees(read, write *ProtoMessage, prefix string, out, seen map[string]bool, depth int) {
	if read == nil || write == nil || depth > maxWriteShapeDepth {
		return
	}
	key := read.identityKey() + "|" + write.identityKey()
	if seen[key] {
		return
	}
	seen[key] = true
	defer delete(seen, key)

	for i := range read.Fields {
		rf := &read.Fields[i]
		wf := write.FindField(rf.Name)
		if wf == nil || rf.Nested == nil || wf.Nested == nil {
			continue
		}
		path := joinPath(prefix, rf.Name)
		if k := rf.Nested.identityKey(); k != "" && k == wf.Nested.identityKey() {
			out[path] = true
			continue
		}
		markSharedSubtrees(rf.Nested, wf.Nested, path, out, seen, depth+1)
	}
}

// payloadRef is where an RPC's resource payload lives.
type payloadRef struct {
	// Field is the request field that wraps the payload, empty when the
	// request is itself the payload.
	Field string
	// Message is the payload with its fields populated, nil when the RPC or
	// its request does not resolve.
	Message *ProtoMessage
}

// resolvePayload is the one answer to which message an RPC writes. It never
// writes the inferred payload into rpc.
func resolvePayload(rpc *RPCConfig, lookup ProtoLookup) payloadRef {
	if rpc == nil {
		return payloadRef{}
	}
	probe := *rpc
	if err := inferRPCPayload(&probe, lookup); err != nil {
		return payloadRef{}
	}
	ref := payloadRef{Field: probe.PayloadField}
	// Look the payload up by name first: a nested field pointer may be an
	// unpopulated stub, while the lookup returns the materialized message.
	if probe.PayloadType != "" {
		if msg, err := lookup(probe.PayloadType); err == nil && msg != nil && len(msg.Fields) > 0 {
			ref.Message = msg
			return ref
		}
	}
	if probe.PayloadField != "" && probe.Request != "" {
		if reqMsg, err := lookup(probe.Request); err == nil && reqMsg != nil {
			if pf := reqMsg.FindField(probe.PayloadField); pf != nil && pf.Nested != nil {
				ref.Message = pf.Nested
				if len(pf.Nested.Fields) == 0 {
					if msg, err := lookup(pf.Nested.Name); err == nil && msg != nil {
						ref.Message = msg
					}
				}
				return ref
			}
		}
	}
	name := probe.PayloadType
	if name == "" {
		name = probe.Request
	}
	if name == "" {
		return ref
	}
	if msg, err := lookup(name); err == nil {
		ref.Message = msg
	}
	return ref
}

// applyOneofArmLifecycle drops Computed from oneof arms the user selects.
// Computed attaches UseStateForUnknown, which anchors the outgoing arm and
// fails apply with "inconsistent result after apply" on a switch; a
// server-reported arm keeps it, since planning that null fails the same check.
//
// Runs after yaml so force_type has collapsed presence-only arms to leaves,
// and before plan-modifier selection.
func applyOneofArmLifecycle(attrs []SchemaAttr, fields map[string]FieldConfig, idx *WriteShapeIndex, parentPath string) {
	for i := range attrs {
		a := &attrs[i]
		fc := entryFor(fields, a)
		path := joinPath(parentPath, writeKey(a, fc))
		if a.IsOneofArm && a.Optional && attrHasSettableLeaf(a, fc, path, idx) {
			a.Computed = false
		}
		applyOneofArmLifecycle(a.NestedAttrs, childFields(fc), idx, path)
	}
}

func childFields(fc *FieldConfig) map[string]FieldConfig {
	if fc == nil {
		return nil
	}
	return fc.Fields
}

// checkOneofArmOverrides reports yaml overrides that re-introduce the anchor
// applyOneofArmLifecycle removes from an arm the user selects. Runs post-merge
// so the subtree it inspects has already had exclude:/todo: pruned.
//
// computed: true warns. The lifecycle pass clears it, so the outcome is still
// correct and the override is merely redundant. An explicit state-pin plan
// modifier is an error: nothing downstream clears it, so it survives onto an
// Optional-only attribute and anchors the outgoing arm anyway. Silently
// stripping it would discard something the author asked for with no feedback.
func checkOneofArmOverrides(attrs []SchemaAttr, fields map[string]FieldConfig, idx *WriteShapeIndex, mc *mergeCtx, parentPath string) {
	for i := range attrs {
		a := &attrs[i]
		fc := entryFor(fields, a)
		path := joinPath(parentPath, writeKey(a, fc))
		// a.Optional mirrors applyOneofArmLifecycle's own condition: it only
		// clears Computed from arms the user selects, so only those can end up
		// with an orphaned pin. A read-only arm keeps its anchor legitimately,
		// even when its own path appears on a write payload, as an empty
		// presence-only arm always does.
		if a.IsOneofArm && a.Optional && fc != nil && attrHasSettableLeaf(a, fc, path, idx) {
			if fc.Computed != nil && *fc.Computed {
				mc.diags.Warnf("oneof", "%s.%s: computed: true on a selectable arm — UseStateForUnknown will anchor it, and switching arms then fails with \"inconsistent result after apply\"; drop the override",
					mc.resourceLabel, path)
			}
			if pin := statePinModifier(fc.PlanModifiers); pin != "" {
				mc.errorf("yaml %s: plan_modifiers lists %s on a selectable oneof arm — it anchors the outgoing arm and switching arms then fails with \"inconsistent result after apply\"; remove it", path, pin)
			}
		}
		checkOneofArmOverrides(a.NestedAttrs, childFields(fc), idx, mc, path)
	}
}

// statePinModifier returns the first state-pinning modifier in names, or "".
// modNone is not a pin: it suppresses the automatic one.
func statePinModifier(names []string) string {
	for _, n := range names {
		if n == modUseStateForUnknown || n == modUseNonNullStateForUnknown {
			return n
		}
	}
	return ""
}

// deriveServerOwnedLifecycle makes every server-owned attribute that states
// no lifecycle computed-only, and fails generation on a computed_only that
// only restates that. A computed_only on an attribute the API accepts is not
// touched: it is the schema declining to expose a writable field.
//
// The identity field counts as server-owned when only the update payload
// carries it: it rides there to address the row, not to be changed.
//
// Runs before yaml, while every attribute still carries its proto name and
// sits at its proto path, so a rename or an extra attribute cannot hide a
// yaml entry and the yaml pass judges children against the final lifecycle
// of their container.
func deriveServerOwnedLifecycle(attrs []SchemaAttr, fields map[string]FieldConfig, idx *WriteShapeIndex, mc *mergeCtx, parentPath, identity string) {
	for i := range attrs {
		a := &attrs[i]
		fc := entryFor(fields, a)
		if !protoBacked(a, fc) {
			continue
		}
		path := joinPath(parentPath, writeKey(a, fc))
		addressOnly := parentPath == "" && path == identity && idx.HasCreate() && !idx.create[path]
		if idx.ServerOwned(path) || addressOnly {
			if fc != nil && fc.ComputedOnly {
				mc.errorf("yaml %s: computed_only is redundant — %q is server-owned on the write shape and is generated computed-only without it; remove the key", path, path)
			}
			if !statesLifecycle(fc) {
				a.Required, a.Optional, a.Computed = false, false, true
			}
		}
		deriveServerOwnedLifecycle(a.NestedAttrs, childFields(fc), idx, mc, path, identity)
	}
}

// deriveRequired marks every attribute the create payload demands a value for
// as Required. It runs before the yaml is applied, so a yaml optional or
// computed still wins. A yaml required that restates the payload fails
// generation. An attribute the yaml creates or moves onto its payload path,
// an extra or a child of an echo_unwrap list, is out of reach here and keeps
// its yaml statement.
func deriveRequired(attrs []SchemaAttr, fields map[string]FieldConfig, idx *WriteShapeIndex, mc *mergeCtx, parentPath string) {
	for i := range attrs {
		a := &attrs[i]
		fc := entryFor(fields, a)
		if !protoBacked(a, fc) {
			continue
		}
		path := joinPath(parentPath, writeKey(a, fc))
		if idx.CreateRequired(path) {
			if fc != nil && fc.Required {
				mc.errorf("yaml %s: required is redundant: the create payload requires %q and the attribute is generated Required without it; remove the key", path, path)
			}
			a.Required, a.Optional, a.Computed = true, false, false
		}
		deriveRequired(a.NestedAttrs, childFields(fc), idx, mc, path)
	}
}

// reportLooserThanCreate reports every attribute the create payload demands a
// value for that the schema leaves optional or computed. It reads the paths
// after the yaml is applied, because echo_unwrap moves an attribute onto its
// payload path only then. A computed extra that reads a required field back
// under another name, such as an id taken from name, is not reported while
// the field's own attribute sits beside it and is judged.
func reportLooserThanCreate(attrs []SchemaAttr, fields map[string]FieldConfig, idx *WriteShapeIndex, mc *mergeCtx, parentPath string) {
	own := map[string]bool{}
	for i := range attrs {
		if fc := entryFor(fields, &attrs[i]); protoBacked(&attrs[i], fc) && (fc == nil || !fc.Extra) {
			own[writeKey(&attrs[i], fc)] = true
		}
	}
	for i := range attrs {
		a := &attrs[i]
		fc := entryFor(fields, a)
		if !protoBacked(a, fc) {
			continue
		}
		key := writeKey(a, fc)
		path := joinPath(parentPath, key)
		mirror := fc != nil && fc.Extra && !a.Optional && own[key]
		if idx.CreateRequired(path) && !a.Required && !mirror {
			mc.diags.Infof("required", "%s %s: the create payload requires a value and the schema leaves the attribute optional or computed", mc.resourceLabel, path)
		}
		reportLooserThanCreate(a.NestedAttrs, childFields(fc), idx, mc, path)
	}
}

// statesLifecycle reports whether yaml decides the attribute's lifecycle.
func statesLifecycle(fc *FieldConfig) bool {
	return fc != nil && (fc.Required || fc.ComputedOnly || fc.Optional != nil || fc.Computed != nil)
}

// warnWriteShapeDisagreements fails generation on a user-settable attribute
// the API cannot accept: either no payload carries it, or every payload that
// does marks it OUTPUT_ONLY.
//
// Synthetic attributes have no proto path to check. The identity field rides
// the update payload to address the row, not as a mutable field. An
// updatable_out_of_band attribute is written by a side RPC, and so is
// everything below it.
func warnWriteShapeDisagreements(attrs []SchemaAttr, fields map[string]FieldConfig, idx *WriteShapeIndex, mc *mergeCtx, parentPath, identity string) {
	for i := range attrs {
		a := &attrs[i]
		fc := entryFor(fields, a)
		if !protoBacked(a, fc) {
			continue
		}
		path := joinPath(parentPath, writeKey(a, fc))
		if parentPath == "" && writeKey(a, fc) == identity {
			continue
		}
		if fc != nil && fc.UpdatableOutOfBand {
			continue
		}
		userSettable := a.Optional || a.Required
		if userSettable && idx.OutputOnly(path) {
			mc.errorf("write-shape %s.%s: user-settable but %q is OUTPUT_ONLY on every write payload that carries it — the server discards the value; drop the lifecycle statement, or state updatable_out_of_band when a side RPC writes it", mc.resourceLabel, path, path)
		}
		if !idx.SettableAuthoritative(path) {
			warnWriteShapeDisagreements(a.NestedAttrs, childFields(fc), idx, mc, path, identity)
			continue
		}
		if userSettable && !idx.Settable(path) {
			mc.errorf("write-shape %s.%s: user-settable but %q is on no write payload — it cannot be sent; drop the lifecycle statement, or state updatable_out_of_band when a side RPC writes it", mc.resourceLabel, path, path)
		}
		warnWriteShapeDisagreements(a.NestedAttrs, childFields(fc), idx, mc, path, identity)
	}
}

// attrHasSettableLeaf reports whether an attribute carries any writable value:
// a leaf by its own path, an object by any descendant leaf.
func attrHasSettableLeaf(a *SchemaAttr, fc *FieldConfig, path string, idx *WriteShapeIndex) bool {
	if len(a.NestedAttrs) == 0 {
		return idx.Settable(path) && !idx.OutputOnly(path)
	}
	for i := range a.NestedAttrs {
		child := &a.NestedAttrs[i]
		childFC := entryFor(childFields(fc), child)
		if attrHasSettableLeaf(child, childFC, joinPath(path, writeKey(child, childFC)), idx) {
			return true
		}
	}
	return false
}

// protoBacked reports whether an attribute has a proto field behind it. TF-only
// conveniences (allow_deletion, cluster_api_url, password_wo) never appear on a
// payload and must not be judged against one.
func protoBacked(a *SchemaAttr, fc *FieldConfig) bool {
	if a.ProtoName != "" {
		return true
	}
	return fc != nil && (fc.FromProto != "" || fc.ExpandProtoName != "")
}

// deriveNestedRequiresReplace marks every nested user-settable leaf the
// update payload does not carry with RequiresReplace: a change to it cannot be
// sent in place. Top-level attributes are covered by the mask contract. Only
// leaves are marked, because the update mask applies per leaf and a container
// whose leaves are each covered needs no marker of its own. A yaml
// RequiresReplace that restates the payload fails generation.
//
// A leaf whose yaml states a modifier that decides replacement or state for
// itself (a conditional replace, a write-once rule, None) is reported and
// left alone: a plain marker beside it would undo the condition, or replace
// on every plan once None has kept the state pin off.
func deriveNestedRequiresReplace(attrs []SchemaAttr, fields map[string]FieldConfig, idx *WriteShapeIndex, mc *mergeCtx, parentPath string) {
	for i := range attrs {
		a := &attrs[i]
		fc := entryFor(fields, a)
		if !protoBacked(a, fc) || (fc != nil && fc.UpdatableOutOfBand) {
			continue
		}
		path := joinPath(parentPath, writeKey(a, fc))
		if parentPath != "" && len(a.NestedAttrs) == 0 && (a.Optional || a.Required) && idx.UpdatableAuthoritative(path) && !idx.Updatable(path) {
			switch {
			case fc != nil && hasRequiresReplace(fc.PlanModifiers):
				mc.errorf("yaml %s: plan_modifiers RequiresReplace is redundant: the update payload does not carry %q and the attribute is generated with it; remove it", path, path)
			case statesOwnModifier(a.PlanModifierNames):
				mc.diags.Warnf("nested-rr", "%s.%s: settable but absent from the update payload, and its own plan modifier decides replacement, so none is derived",
					mc.resourceLabel, path)
			case !hasRequiresReplace(a.PlanModifierNames):
				a.PlanModifierNames = append(a.PlanModifierNames, modRequiresReplace)
			}
		}
		deriveNestedRequiresReplace(a.NestedAttrs, childFields(fc), idx, mc, path)
	}
}

// reportImmutableOnUpdate reports every user-settable leaf the update payload
// carries and marks IMMUTABLE while no plan modifier guards a change. The API
// accepts the first value in place and rejects a later one, so a plain
// RequiresReplace would be wrong and nothing is derived.
func reportImmutableOnUpdate(attrs []SchemaAttr, fields map[string]FieldConfig, idx *WriteShapeIndex, mc *mergeCtx, parentPath string) {
	for i := range attrs {
		a := &attrs[i]
		fc := entryFor(fields, a)
		if !protoBacked(a, fc) {
			continue
		}
		path := joinPath(parentPath, writeKey(a, fc))
		if len(a.NestedAttrs) == 0 && (a.Optional || a.Required) && idx.Updatable(path) &&
			idx.UpdateBehavior(path).Has(BehaviorImmutable) &&
			!hasRequiresReplace(a.PlanModifierNames) && !statesOwnModifier(a.PlanModifierNames) {
			mc.diags.Infof("immutable", "%s.%s: the update payload carries the field as IMMUTABLE and no plan modifier guards a change",
				mc.resourceLabel, path)
		}
		reportImmutableOnUpdate(a.NestedAttrs, childFields(fc), idx, mc, path)
	}
}

// statesOwnModifier reports a modifier other than the plain marker and the
// state pins, which only fill an unknown and leave replacement to the marker.
func statesOwnModifier(names []string) bool {
	for _, n := range names {
		if n != modRequiresReplace && n != modUseStateForUnknown && n != modUseStateForUnknownIfParentInState {
			return true
		}
	}
	return false
}

func hasRequiresReplace(names []string) bool {
	for _, n := range names {
		if n == modRequiresReplace {
			return true
		}
	}
	return false
}

// AttrsWithoutLifecycle returns the paths of attributes stating no lifecycle.
// Terraform requires at least one of Required/Optional/Computed, and the
// generator supplies no default, so silence means a proto field arrived that
// nobody dispositioned.
func AttrsWithoutLifecycle(attrs []SchemaAttr) []string {
	var out []string
	var walk func(as []SchemaAttr, prefix string)
	walk = func(as []SchemaAttr, prefix string) {
		for i := range as {
			a := &as[i]
			path := joinPath(prefix, a.Name)
			if !a.Required && !a.Optional && !a.Computed {
				out = append(out, path)
			}
			walk(a.NestedAttrs, path)
		}
	}
	walk(attrs, "")
	return out
}
