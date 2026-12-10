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

package validators

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/redpanda-data/terraform-provider-redpanda/redpanda/utils/enums"
)

var _ validator.String = NetworkAccessModeValidator{}

const networkAccessModeRule = "value must be private or public, in any capitalization, with or without the NETWORK_ACCESS_MODE_ prefix"

// NetworkAccessModeValidator accepts exactly the spellings the string-to-enum
// mapper sends as a mode. Any other value would be sent as "not set" and
// dropped by the control plane.
type NetworkAccessModeValidator struct{}

// Description provides a description of the validator.
func (NetworkAccessModeValidator) Description(_ context.Context) string {
	return networkAccessModeRule
}

// MarkdownDescription provides a description of the validator in markdown format.
func (NetworkAccessModeValidator) MarkdownDescription(_ context.Context) string {
	return networkAccessModeRule
}

// ValidateString rejects a value that names no network access mode.
func (NetworkAccessModeValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if _, ok := enums.CanonicalNetworkAccessMode(req.ConfigValue.ValueString()); !ok {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid API Gateway Access",
			networkAccessModeRule+", got: "+req.ConfigValue.ValueString(),
		)
	}
}
