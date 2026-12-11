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
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func collected(t *testing.T, cfg *Config) *Diagnostics {
	t.Helper()
	d := NewDiagnostics(nil)
	cfg.SetDiagnostics(d)
	return d
}

func rendered(d *Diagnostics) []string {
	var out []string
	for _, e := range d.Entries() {
		out = append(out, e.String())
	}
	return out
}

func hasDiagnostic(d *Diagnostics, sev Severity, code, substr string) bool {
	for _, e := range d.Entries() {
		if e.Severity == sev && e.Code == code && strings.Contains(e.Message, substr) {
			return true
		}
	}
	return false
}

func TestMerge_TimestampEntryIsCollected(t *testing.T) {
	cfg := &Config{Fields: map[string]FieldConfig{
		"name":       {Required: true},
		"nested":     {ComputedOnly: true},
		"created_at": {ComputedOnly: true},
	}}
	d := collected(t, cfg)
	if _, _, _, errs := Merge(makeDriftProto(), cfg, "resource", nil); len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if !hasDiagnostic(d, SeverityWarn, "timestamp", "created_at") {
		t.Errorf("want a timestamp warning naming created_at, got %v", d.Entries())
	}
}

func TestMerge_SyntheticTimestampEntryIsCollected(t *testing.T) {
	yes := true
	cfg := &Config{Fields: map[string]FieldConfig{
		"name":   {Required: true},
		"nested": {ComputedOnly: true},
		"extras": {Synthetic: true, Optional: &yes, Fields: map[string]FieldConfig{
			"updated_at": {Optional: &yes, Type: "string"},
			"note":       {Optional: &yes, Type: "string"},
		}},
	}}
	d := collected(t, cfg)
	if _, _, _, errs := Merge(makeDriftProto(), cfg, "resource", nil); len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if !hasDiagnostic(d, SeverityWarn, "timestamp", `"extras.updated_at"`) {
		t.Errorf("want a timestamp warning naming extras.updated_at, got %v", d.Entries())
	}
}

func TestMerge_TodoEntryIsCollected(t *testing.T) {
	yes := true
	cfg := &Config{Fields: map[string]FieldConfig{
		"name": {Required: true},
		"nested": {Optional: &yes, Fields: map[string]FieldConfig{
			"value": {Todo: true},
		}},
	}}
	d := collected(t, cfg)
	if _, _, _, errs := Merge(makeDriftProto(), cfg, "resource", nil); len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if !hasDiagnostic(d, SeverityWarn, "todo", `"nested.value"`) {
		t.Errorf("want a todo warning naming nested.value, got %v", d.Entries())
	}
}

func TestBridgeWriteShapeRules_ShapeMismatchIsCollected(t *testing.T) {
	read, write := bridgeShapes()
	cfg, lookup := bridgeConfigAndLookup(read, write)
	d := collected(t, cfg)
	if err := BridgeWriteShapeRules(read, cfg, "resource", lookup); err != nil {
		t.Fatalf("BridgeWriteShapeRules: %v", err)
	}
	if !hasDiagnostic(d, SeverityWarn, "rule-bridge", "mode") {
		t.Errorf("want a rule-bridge warning for mode, whose cardinality differs between the shapes, got %v", d.Entries())
	}
}

func TestMerge_RepeatedRuleOnNonListIsCollected(t *testing.T) {
	yes := true
	proto := &ProtoMessage{Name: "Thing", Fields: []ProtoField{
		{Name: "labels", Kind: KindString, Cardinality: KindRepeated, ValidateRules: fieldRulesRepeated(1, 5, false)},
	}}
	cfg := &Config{Fields: map[string]FieldConfig{
		"labels": {Optional: &yes, ForceType: AttrTypeString},
	}}
	d := collected(t, cfg)
	if _, _, _, errs := Merge(proto, cfg, "resource", nil); len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if !hasDiagnostic(d, SeverityWarn, "repeated-rule", "labels") {
		t.Errorf("want a repeated-rule warning for labels, got %v", d.Entries())
	}
}

// directOutputAllowed lists, by the start of the format string, the only
// direct writes the generator may make: the env-gated classifier trace and the
// printers for fatal errors.
var directOutputAllowed = []string{
	"DEBUG classifier",
	"schemagen: merge error:",
	"schemagen: %s: no lifecycle declared",
}

// directWrite classifies a call as output that skips Diagnostics. A write to
// a standard stream is one whatever it says. A log call is one only when its
// text reads as a warning, since log also carries progress lines.
func directWrite(call *ast.CallExpr) (text string, direct bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", false
	}
	for _, arg := range call.Args {
		if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			text, _ = strconv.Unquote(lit.Value)
			break
		}
	}
	name := sel.Sel.Name
	switch {
	case pkg.Name == "fmt" && strings.HasPrefix(name, "Print"):
		return text, true
	case pkg.Name == "fmt" && strings.HasPrefix(name, "Fprint") && len(call.Args) > 0:
		w, ok := call.Args[0].(*ast.SelectorExpr)
		if !ok {
			return "", false
		}
		x, ok := w.X.(*ast.Ident)
		return text, ok && x.Name == "os" && (w.Sel.Name == "Stderr" || w.Sel.Name == "Stdout")
	case pkg.Name == "log" && (strings.HasPrefix(name, "Print") || strings.HasPrefix(name, "Fatal") || strings.HasPrefix(name, "Panic")):
		return text, strings.Contains(strings.ToLower(text), "warn")
	default:
		return "", false
	}
}

func TestNoDiagnosticBypassesTheCollector(t *testing.T) {
	fset := token.NewFileSet()
	parsed := 0
	for _, glob := range []string{"*.go", "../../cmd/schemagen/*.go"} {
		paths, err := filepath.Glob(glob)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			parsed++
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				text, direct := directWrite(call)
				if !direct {
					return true
				}
				for _, a := range directOutputAllowed {
					if strings.HasPrefix(text, a) {
						return true
					}
				}
				t.Errorf("%s writes a diagnostic outside the collector: %q", fset.Position(call.Pos()), text)
				return true
			})
		}
	}
	if parsed < 20 {
		t.Fatalf("parsed only %d source files; the directories no longer match the generator", parsed)
	}
}

func TestDirectWrite(t *testing.T) {
	cases := map[string]bool{
		`fmt.Fprintf(os.Stderr, "WARN x\n")`:    true,
		`fmt.Fprintln(os.Stdout, "anything")`:   true,
		`fmt.Printf("WARN x\n")`:                true,
		`fmt.Println("plain")`:                  true,
		`log.Println("WARN x")`:                 true,
		`log.Print("WARNING: x")`:               true,
		`log.Printf("warning: %s", p)`:          true,
		"log.Printf(\n\t\"WARN late literal\")": true,
		`log.Printf("Generated %s", p)`:         false,
		`fmt.Fprintf(w, "WARN x")`:              false,
		`diags.Warnf("code", "x")`:              false,
	}
	for src, want := range cases {
		expr, err := parser.ParseExpr(src)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if _, got := directWrite(expr.(*ast.CallExpr)); got != want {
			t.Errorf("directWrite(%s) = %v, want %v", src, got, want)
		}
	}
}
