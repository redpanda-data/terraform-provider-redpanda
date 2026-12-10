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

package main

import (
	"os/exec"
	"testing"
)

// The shell test is the specification of fetch-verified.sh; this runs it in
// the unit tier so a change to the script cannot pass CI untested.
func TestFetchVerifiedScript(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "./fetch_verified_test.sh").CombinedOutput()
	if err != nil {
		t.Fatalf("fetch_verified_test.sh: %v\n%s", err, out)
	}
}
