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
	"fmt"
	"os"
	"strings"
)

type ancestorFrame struct {
	Name               string
	NullablePostCreate bool
}

func frameForAttr(attr *SchemaAttr) ancestorFrame {
	alwaysSet := attr.Required || (attr.Computed && !attr.Optional)
	return ancestorFrame{
		Name:               attr.Name,
		NullablePostCreate: !alwaysSet,
	}
}

const (
	// modRequiresReplace is the unconditional marker. A conditional
	// RequiresReplaceIf* still lets non-triggering edits reach the update path,
	// so it never counts as coverage.
	modRequiresReplace           = "RequiresReplace"
	modUseStateForUnknown        = "UseStateForUnknown"
	modUseNonNullStateForUnknown = "UseNonNullStateForUnknown"
	// modUseStateForUnknownIfParentInState pins prior state, null included,
	// whenever the enclosing object existed in prior state. It is the verdict
	// for a computed-only collection under a nullable parent: a proto3
	// repeated or map field arrives as nil when the server has nothing, which
	// flattens to null, and UseNonNullStateForUnknown never holds a null.
	modUseStateForUnknownIfParentInState = "UseStateForUnknownIfParentInState"
	// modNone is a sentinel meaning "emit no plan modifier": it suppresses the
	// auto-added state modifier. For a computed leaf whose value changes with a
	// sibling (e.g. a URL empty until `enabled` flips true), a state-pin modifier
	// would pin the stale value and trip inconsistent-result.
	modNone = "None"
)

func chooseStateModifier(ancestors []ancestorFrame, leafIsUserInput, leafIsCollection bool) string {
	for _, a := range ancestors {
		if a.NullablePostCreate {
			if leafIsUserInput {
				return modUseStateForUnknown
			}
			if leafIsCollection {
				return modUseStateForUnknownIfParentInState
			}
			return modUseNonNullStateForUnknown
		}
	}
	return modUseStateForUnknown
}

func classifierReason(ancestors []ancestorFrame, leafIsUserInput bool, verdict string) string {
	if len(ancestors) == 0 {
		return "top-level computed field (no nullable parent)"
	}
	if verdict == modUseNonNullStateForUnknown {
		for _, a := range ancestors {
			if a.NullablePostCreate {
				return fmt.Sprintf("ancestor %q can be null after Create and leaf is computed_only (framework's child-of-nullable-parent niche)", a.Name)
			}
		}
	}
	if verdict == modUseStateForUnknownIfParentInState {
		for _, a := range ancestors {
			if a.NullablePostCreate {
				return fmt.Sprintf("ancestor %q can be null after Create and leaf is a computed_only collection: the wire sends an empty collection as absent, so the leaf is null in state and only a null-holding pin avoids perpetual diff", a.Name)
			}
		}
	}
	if leafIsUserInput {
		for _, a := range ancestors {
			if a.NullablePostCreate {
				return fmt.Sprintf("ancestor %q can be null after Create but leaf is Optional+Computed — terminal-null is plausible, UseStateForUnknown avoids perpetual diff", a.Name)
			}
		}
	}
	return "all ancestors are always-set (Required or computed_only)"
}

// diagnoseOverride judges a yaml state pin against the one the generator
// picks. derived says the generator adds its pick to this attribute, which it
// does only for a computed attribute with no default; a yaml pin equal to it
// and listed alone is then a restatement and fails generation. Where nothing
// is derived the yaml pin is the only one and passes, and beside another
// modifier it fixes the order or stands in for a pin that modifier keeps off.
// A pin that differs from the pick fails unless codegen.yaml acknowledges it.
func diagnoseOverride(mc *mergeCtx, fieldPath string, modifiers []string, leafIsUserInput, leafIsCollection, derived bool) {
	resourceLabel, ancestors := mc.resourceLabel, mc.ancestors
	var hasUseState, hasUseNonNull bool
	for _, m := range modifiers {
		switch m {
		case modUseStateForUnknown:
			hasUseState = true
		case modUseNonNullStateForUnknown:
			hasUseNonNull = true
		default:
			// other plan modifiers don't affect this classifier
		}
	}
	if !hasUseState && !hasUseNonNull {
		return
	}
	if hasUseState && hasUseNonNull {
		mc.errorf("yaml %s: plan_modifiers lists both UseStateForUnknown and UseNonNullStateForUnknown; choose one", fieldPath)
		return
	}
	expected := chooseStateModifier(ancestors, leafIsUserInput, leafIsCollection)
	got := modUseStateForUnknown
	if hasUseNonNull {
		got = modUseNonNullStateForUnknown
	}
	reason := classifierReason(ancestors, leafIsUserInput, expected)
	if got == expected {
		if derived && len(modifiers) == 1 {
			mc.errorf("yaml %s: plan_modifiers %s is redundant: the generator adds it (%s); remove it", fieldPath, got, reason)
		}
		return
	}
	if mc.statePins.allows(resourceLabel, fieldPath) {
		return
	}
	mc.errorf("yaml %s: plan_modifiers %s disagrees with the generator's pick, %s (%s); remove it, or acknowledge it with a reason under state_pins in codegen.yaml",
		fieldPath, got, expected, reason)
}

const classifierUnknownLabel = "<unknown>"

func classifierResourceLabel(cfg *Config) string {
	if cfg == nil {
		return classifierUnknownLabel
	}
	if cfg.APISchema != "" {
		return cfg.APISchema
	}
	return classifierUnknownLabel
}

func classifierDebug() bool {
	return strings.EqualFold(os.Getenv("SCHEMAGEN_CLASSIFIER_DEBUG"), "1") ||
		strings.EqualFold(os.Getenv("SCHEMAGEN_CLASSIFIER_DEBUG"), "true")
}

func debugClassify(resourceLabel, fieldPath, verdict string, ancestors []ancestorFrame, leafIsUserInput, leafIsCollection bool) {
	if !classifierDebug() {
		return
	}
	parts := make([]string, 0, len(ancestors))
	for _, a := range ancestors {
		nullable := "set"
		if a.NullablePostCreate {
			nullable = "nullable"
		}
		parts = append(parts, fmt.Sprintf("%s:%s", a.Name, nullable))
	}
	chain := strings.Join(parts, ",")
	if chain == "" {
		chain = "(top-level)"
	}
	leafKind := "computed_only"
	if leafIsUserInput {
		leafKind = "optional+computed"
	}
	if leafIsCollection {
		leafKind += " collection"
	}
	fmt.Fprintf(os.Stderr, "DEBUG classifier %s.%s → %s [ancestors: %s] [leaf: %s]\n",
		resourceLabel, fieldPath, verdict, chain, leafKind)
}
