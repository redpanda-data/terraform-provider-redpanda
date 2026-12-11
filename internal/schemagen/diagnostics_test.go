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
	"bytes"
	"testing"
)

func TestDiagnostics_CollectsAndEchoes(t *testing.T) {
	var out bytes.Buffer
	d := NewDiagnostics(&out)

	d.Warnf("nested-rr", "%s.%s: settable but absent", "Thing", "a.b")
	d.Infof("classifier", "Thing.c: override is redundant")

	got := d.Entries()
	if len(got) != 2 {
		t.Fatalf("want 2 entries, got %d: %v", len(got), got)
	}
	if got[0].Severity != SeverityWarn || got[0].Code != "nested-rr" || got[0].Message != "Thing.a.b: settable but absent" {
		t.Errorf("first entry = %+v", got[0])
	}
	if got[1].Severity != SeverityInfo || got[1].Code != "classifier" {
		t.Errorf("second entry = %+v", got[1])
	}
	want := "WARN nested-rr Thing.a.b: settable but absent\nINFO classifier Thing.c: override is redundant\n"
	if out.String() != want {
		t.Errorf("echo =\n%q\nwant\n%q", out.String(), want)
	}
}

func TestDiagnostics_NilCollectorDiscards(t *testing.T) {
	var d *Diagnostics
	d.Warnf("x", "y")
	d.Infof("x", "y")
	if n := len(d.Entries()); n != 0 {
		t.Errorf("nil collector holds %d entries", n)
	}
}

func TestConfig_DiagnosticsDefaultsAndIsStable(t *testing.T) {
	cfg := &Config{}
	first := cfg.Diagnostics()
	if first == nil {
		t.Fatal("a config with no collector set must supply one")
	}
	if cfg.Diagnostics() != first {
		t.Error("the default collector must be the same one on every call")
	}
	set := NewDiagnostics(nil)
	cfg.SetDiagnostics(set)
	if cfg.Diagnostics() != set {
		t.Error("SetDiagnostics must replace the default")
	}
}
