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
	"fmt"
	"io"
	"os"
)

// Severity ranks a Diagnostic. Failures are not diagnostics: they leave Merge
// as errors and stop generation.
type Severity int

const (
	// SeverityInfo marks a yaml statement that is correct but unnecessary.
	SeverityInfo Severity = iota
	// SeverityWarn marks something a maintainer must read and act on.
	SeverityWarn
)

func (s Severity) String() string {
	if s == SeverityInfo {
		return "INFO"
	}
	return "WARN"
}

// Diagnostic is one non-fatal finding of a generation run. Code names the
// check that raised it, so a test or a later promotion to an error can select
// by check without matching message text.
type Diagnostic struct {
	Severity Severity
	Code     string
	Message  string
}

func (d Diagnostic) String() string {
	return fmt.Sprintf("%s %s %s", d.Severity, d.Code, d.Message)
}

// Diagnostics collects every Diagnostic of a run and echoes each to out as it
// arrives. A nil *Diagnostics discards.
type Diagnostics struct {
	out     io.Writer
	entries []Diagnostic
}

// NewDiagnostics returns a collector echoing to out; a nil out collects
// without echoing.
func NewDiagnostics(out io.Writer) *Diagnostics {
	return &Diagnostics{out: out}
}

// Warnf records a warning raised by the check named code.
func (d *Diagnostics) Warnf(code, format string, args ...any) {
	d.addf(SeverityWarn, code, format, args...)
}

// Infof records an informational finding raised by the check named code.
func (d *Diagnostics) Infof(code, format string, args ...any) {
	d.addf(SeverityInfo, code, format, args...)
}

func (d *Diagnostics) addf(sev Severity, code, format string, args ...any) {
	if d == nil {
		return
	}
	entry := Diagnostic{Severity: sev, Code: code, Message: fmt.Sprintf(format, args...)}
	d.entries = append(d.entries, entry)
	if d.out != nil {
		fmt.Fprintln(d.out, entry.String())
	}
}

// Entries returns what the run has reported so far, in order.
func (d *Diagnostics) Entries() []Diagnostic {
	if d == nil {
		return nil
	}
	return append([]Diagnostic(nil), d.entries...)
}

// SetDiagnostics attaches the collector every pass of this run reports to.
func (c *Config) SetDiagnostics(d *Diagnostics) { c.diagnostics = d }

// Diagnostics returns the run's collector. A config with none attached gets
// one echoing to stderr, so an unconfigured caller still sees every finding.
func (c *Config) Diagnostics() *Diagnostics {
	if c == nil {
		return nil
	}
	if c.diagnostics == nil {
		c.diagnostics = NewDiagnostics(os.Stderr)
	}
	return c.diagnostics
}
