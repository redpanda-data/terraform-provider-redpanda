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

package main

import (
	"io"
	"testing"

	"github.com/redpanda-data/terraform-provider-redpanda/internal/schemagen"
)

// A warning or an informational finding leaves the run passing; an
// error-severity finding from a check outside the merge fails it.
func TestDiagnosedFailures(t *testing.T) {
	d := schemagen.NewDiagnostics(io.Discard)
	d.Warnf("todo", "placeholder")
	d.Infof("immutable", "finding")
	if err := diagnosedFailures(d); err != nil {
		t.Fatalf("warnings and findings must pass, got %v", err)
	}
	d.Errorf("clustermask", "stale key")
	if err := diagnosedFailures(d); err == nil {
		t.Fatal("an error-severity finding must fail the run")
	}
}
