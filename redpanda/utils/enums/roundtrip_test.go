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

package enums_test

import (
	"testing"

	controlplanev1 "buf.build/gen/go/redpandadata/cloud/protocolbuffers/go/redpanda/api/controlplane/v1"
	corev2 "buf.build/gen/go/redpandadata/core/protocolbuffers/go/redpanda/core/admin/v2"
	"github.com/redpanda-data/terraform-provider-redpanda/redpanda/utils/enums"
	"github.com/stretchr/testify/assert"
)

// TestShadowLinkFilterEnumSpellings pins the contract between the schema
// OneOf validators on the shadowlink filter enums and the generated mappers:
// every spelling the schema accepts must round-trip String→proto→String
// unchanged, or applies fail with an inconsistent-result error. It also pins
// why the aliased and proto-long spellings are excluded from OneOf.
func TestShadowLinkFilterEnumSpellings(t *testing.T) {
	t.Run("advertised filter_type spellings round-trip", func(t *testing.T) {
		for _, s := range []string{"INCLUDE", "EXCLUDE"} {
			e := enums.StringToFilterType(s)
			assert.NotEqual(t, corev2.FilterType_FILTER_TYPE_UNSPECIFIED, e, "spelling %q maps to UNSPECIFIED", s)
			assert.Equal(t, s, enums.FilterTypeToString(e), "spelling %q does not round-trip", s)
		}
	})

	t.Run("advertised pattern_type spellings round-trip", func(t *testing.T) {
		for _, s := range []string{"LITERAL", "PREFIX"} {
			e := enums.StringToPatternType(s)
			assert.NotEqual(t, corev2.PatternType_PATTERN_TYPE_UNSPECIFIED, e, "spelling %q maps to UNSPECIFIED", s)
			assert.Equal(t, s, enums.PatternTypeToString(e), "spelling %q does not round-trip", s)
		}
	})

	t.Run("aliased PREFIXED cannot round-trip", func(t *testing.T) {
		e := enums.StringToPatternType("PREFIXED")
		assert.Equal(t, corev2.PatternType_PATTERN_TYPE_PREFIX, e)
		assert.Equal(t, "PREFIX", enums.PatternTypeToString(e))
	})

	t.Run("proto-long spellings coerce to UNSPECIFIED", func(t *testing.T) {
		assert.Equal(t, corev2.FilterType_FILTER_TYPE_UNSPECIFIED, enums.StringToFilterType("FILTER_TYPE_INCLUDE"))
		assert.Equal(t, corev2.PatternType_PATTERN_TYPE_UNSPECIFIED, enums.StringToPatternType("PATTERN_TYPE_LITERAL"))
	})
}

// TestAPIGatewayAccessSpellings pins what redpanda_cluster.api_gateway_access
// accepts: either mode in any capitalization, with or without the enum
// prefix. Everything else, the literal UNSPECIFIED included, names no mode,
// and the mapper sends it as "not set".
func TestAPIGatewayAccessSpellings(t *testing.T) {
	private := controlplanev1.NetworkAccessMode_NETWORK_ACCESS_MODE_PRIVATE
	public := controlplanev1.NetworkAccessMode_NETWORK_ACCESS_MODE_PUBLIC
	accepted := map[string]controlplanev1.NetworkAccessMode{
		"NETWORK_ACCESS_MODE_PRIVATE": private,
		"network_access_mode_private": private,
		"PRIVATE":                     private,
		"private":                     private,
		"Private":                     private,
		"NETWORK_ACCESS_MODE_PUBLIC":  public,
		"public":                      public,
		"Public":                      public,
	}
	for s, want := range accepted {
		canonical, ok := enums.CanonicalNetworkAccessMode(s)
		assert.True(t, ok, "spelling %q is not accepted", s)
		assert.Equal(t, want.String(), canonical, "spelling %q", s)
		assert.Equal(t, want, enums.StringToNetworkAccessMode(s), "spelling %q", s)
	}
	for _, s := range []string{"", "internal", "UNSPECIFIED", "NETWORK_ACCESS_MODE_UNSPECIFIED", "unspecified", " private", "NETWORK_ACCESS_MODE_", "PRIVATE_"} {
		_, ok := enums.CanonicalNetworkAccessMode(s)
		assert.False(t, ok, "spelling %q is accepted", s)
		assert.Equal(t, controlplanev1.NetworkAccessMode_NETWORK_ACCESS_MODE_UNSPECIFIED, enums.StringToNetworkAccessMode(s), "spelling %q", s)
	}
	for _, mode := range []controlplanev1.NetworkAccessMode{private, public} {
		assert.Equal(t, mode, enums.StringToNetworkAccessMode(enums.NetworkAccessModeToString(mode)), "%s does not round-trip", mode)
	}
}
