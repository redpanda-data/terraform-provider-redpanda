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

// TestToolStatusScript runs the status-order check through the task binary;
// the unit tier runs under it.
func TestToolStatusScript(t *testing.T) {
	if _, err := exec.LookPath("task"); err != nil {
		t.Skip("task is not on PATH; the status test needs the task runner")
	}
	out, err := exec.CommandContext(t.Context(), "./tool_status_test.sh").CombinedOutput()
	if err != nil {
		t.Fatalf("tool_status_test.sh: %v\n%s", err, out)
	}
}
