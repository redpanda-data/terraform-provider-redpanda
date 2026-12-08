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

package validators_test

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/redpanda-data/terraform-provider-redpanda/redpanda/validators"
	"github.com/stretchr/testify/assert"
)

func TestNetworkAccessModeValidator(t *testing.T) {
	testCases := []struct {
		name        string
		value       types.String
		expectError bool
	}{
		{name: "null", value: types.StringNull()},
		{name: "unknown", value: types.StringUnknown()},
		{name: "short lowercase", value: types.StringValue("private")},
		{name: "short uppercase", value: types.StringValue("PUBLIC")},
		{name: "mixed case", value: types.StringValue("Private")},
		{name: "full name", value: types.StringValue("NETWORK_ACCESS_MODE_PUBLIC")},
		{name: "full name lowercase", value: types.StringValue("network_access_mode_private")},
		{name: "empty", value: types.StringValue(""), expectError: true},
		{name: "not a mode", value: types.StringValue("internal"), expectError: true},
		{name: "short unspecified", value: types.StringValue("unspecified"), expectError: true},
		{name: "full unspecified", value: types.StringValue("NETWORK_ACCESS_MODE_UNSPECIFIED"), expectError: true},
		{name: "padded", value: types.StringValue(" private"), expectError: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			req := validator.StringRequest{Path: path.Root("api_gateway_access"), ConfigValue: tc.value}
			resp := &validator.StringResponse{}
			validators.NetworkAccessModeValidator{}.ValidateString(context.Background(), req, resp)
			assert.Equal(t, tc.expectError, resp.Diagnostics.HasError(), "diagnostics: %v", resp.Diagnostics)
		})
	}
}
