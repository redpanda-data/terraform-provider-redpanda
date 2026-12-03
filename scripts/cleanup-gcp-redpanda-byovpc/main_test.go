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
	"encoding/base64"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// run with no TMPDIR, HOME or working directory to write into still hands
// the key to the clients; TestSweeperWritesNoFiles pins the rest.
func TestRunKeepsTheKeyOffDisk(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "missing")
	t.Setenv("TMPDIR", tmp)
	home := filepath.Join(t.TempDir(), "missing")
	t.Setenv("HOME", home)
	cwd := t.TempDir()
	t.Chdir(cwd)
	if err := os.Remove(cwd); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	key := `{"type":"service_account","project_id":"canary-project","client_email":"canary@example.invalid","private_key":"not a key"}`
	t.Setenv("GOOGLE_CREDENTIALS_BASE64", base64.StdEncoding.EncodeToString([]byte(key)))
	cfg := &CleanupConfig{ProjectID: "canary-project", UseCredsBase64: true, DryRun: true}
	opts, err := credentialOptions(cfg)
	if err != nil || len(opts) != 1 {
		t.Fatalf("credentialOptions() = %v, %v; want one client option and no temp file", opts, err)
	}
	if got := os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"); got != "" {
		t.Errorf("GOOGLE_APPLICATION_CREDENTIALS = %q; the key must stay in memory", got)
	}
	code, out := runCapturingStdout(t, cfg)
	if code == 0 {
		t.Error("run exited 0 with a key no client can use")
	}
	if !strings.Contains(out, "could not parse key") {
		t.Errorf("run failed before the clients saw the key:\n%s", out)
	}
	// The canary key stops run at the first constructor that parses it, so
	// this test covers the path up to that point; TestSweeperWritesNoFiles
	// and TestInitializeClientsHandEveryClientTheOptions cover the rest
	// statically.
	for _, dir := range []string{tmp, home, cwd} {
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s exists; run created it to write a file", dir)
		}
	}
}

// Every Google client constructor in the package takes the credential
// options; a client built without them falls back to the default
// credentials, which the test above cannot see. The check is syntactic: it
// matches `pkg.NewX(..., opts...)` and trusts the name, so a local `opts`
// that shadows the parameter would pass. Dot and blank imports are refused
// below, so a constructor cannot hide behind an unqualified call.
func TestInitializeClientsHandEveryClientTheOptions(t *testing.T) {
	files, paths := parseSweeper(t)
	constructors := 0
	for file, fset := range files {
		{
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !strings.HasPrefix(sel.Sel.Name, "New") {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok || !googlePackage(paths[file][pkg.Name]) {
					return true
				}
				constructors++
				last, isIdent := lastIdent(call)
				if call.Ellipsis == token.NoPos || !isIdent || last != "opts" {
					t.Errorf("%s: %s is built without opts...", fset.Position(call.Pos()), sel.Sel.Name)
				}
				return true
			})
		}
	}
	if constructors != 11 {
		t.Errorf("found %d client constructors, want 11", constructors)
	}
}

// packageNames asks the go tool for each import's package clause name, which
// is what an unaliased import binds; the last path element is not always it.
func packageNames(t *testing.T, imports []string) map[string]string {
	t.Helper()
	args := append([]string{"list", "-f", "{{.ImportPath}} {{.Name}}"}, imports...)
	out, err := exec.Command("go", args...).Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	names := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if path, name, ok := strings.Cut(line, " "); ok {
			names[path] = name
		}
	}
	return names
}

func googlePackage(path string) bool {
	return strings.HasPrefix(path, "cloud.google.com/") || strings.HasPrefix(path, "google.golang.org/")
}

func lastIdent(call *ast.CallExpr) (string, bool) {
	if len(call.Args) == 0 {
		return "", false
	}
	id, ok := call.Args[len(call.Args)-1].(*ast.Ident)
	if !ok {
		return "", false
	}
	return id.Name, true
}

// parseSweeper parses every non-test file of the package and maps each
// file's import names to their paths, so a guard sees the whole package
// and resolves an aliased import.
func parseSweeper(t *testing.T) (map[*ast.File]*token.FileSet, map[*ast.File]map[string]string) {
	t.Helper()
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi fs.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	files := map[*ast.File]*token.FileSet{}
	paths := map[*ast.File]map[string]string{}
	var imports []string
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, imp := range file.Imports {
				imports = append(imports, strings.Trim(imp.Path.Value, `"`))
			}
		}
	}
	names := packageNames(t, imports)
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			files[file] = fset
			paths[file] = map[string]string{}
			for _, imp := range file.Imports {
				path := strings.Trim(imp.Path.Value, `"`)
				name := names[path]
				if imp.Name != nil {
					name = imp.Name.Name
				}
				paths[file][name] = path
			}
		}
	}
	if len(files) == 0 {
		t.Fatal("no package files parsed")
	}
	return files, paths
}

func runCapturingStdout(t *testing.T, cfg *CleanupConfig) (int, string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	code := run(cfg)
	_ = w.Close()
	return code, <-done
}

// Role IDs below are real, captured from hallowed-ray-376320 while cleaning up
// the exhausted 300-custom-role limit. One exemplar per family the BYOC agent
// and BYOVPC module actually emit.
func TestMatchesRedpandaRole(t *testing.T) {
	tests := []struct {
		name   string
		roleID string
		want   bool
	}{
		{"byoc agent", "RedpandaAgentd15gpcm3m3s60hr09300", true},
		{"byoc agent oxla storage", "RedpandaAgentOxlaStoraged7sfkn58nt7h826tjlq0", true},
		{"byoc utility", "redpandaUtilityD3pbdh3bahp0cr4s505gUstv", true},
		{"byoc operator", "redpandaOperatorD3pbdh3bahp0cr4s505gU894", true},
		{"byoc connect", "redpandaConnectD3pbdh3bahp0cr4s505g9sx5", true},
		{"byoc connect api", "redpandaConnectApiD3pbdh3bahp0cr4s505g32ja", true},
		{"byoc connectors", "redpandaConnectorsCtc6e82524aq005vbh3g4vsu", true},
		{"byoc console secret manager", "redpandaConsoleSecretManagerCtc6e82524aq005vbh3gGrpl", true},
		{"byoc cluster secrets reader", "redpandaclustersecretsreaderD3pbdh3bahp0cr4s505gRbdh", true},
		{"policy materializer", "policyMaterializerD9kaj3sm225c8b39qa7g", true},
		{"policy materializer list", "policyMaterializerListD9kaj3sm225c8b39qa7g", true},
		{"byovpc module agent", "redpanda_agent_role_123", true},
		{"byovpc module gke utility", "redpanda_gke_utility_role_123", true},
		{"byovpc test user", "byovpc_test_user_role_123", true},

		{"devex role is protected", "devexCustomRole", false},
		{"devex substring anywhere is protected", "redpandaDevexHelper", false},
		{"unrelated custom role", "billingViewer", false},
		{"unrelated role naming a cloud primitive", "customStorageAdmin", false},
		{"redpanda not at the start", "acmeRedpandaHelper", false},
		{"empty", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := matchesRedpandaRole(tt.roleID, "redpanda"); got != tt.want {
				t.Errorf("matchesRedpandaRole(%q) = %v, want %v", tt.roleID, got, tt.want)
			}
		})
	}
}

func TestMatchesRedpandaRoleIsCaseInsensitive(t *testing.T) {
	// the agent mixes cases across families, so a case-sensitive prefix check
	// silently skips every RedpandaAgent* role
	for _, roleID := range []string{
		"RedpandaAgentd15gpcm3m3s60hr09300",
		"redpandaagentd15gpcm3m3s60hr09300",
		"REDPANDAAGENTD15GPCM3M3S60HR09300",
	} {
		if !matchesRedpandaRole(roleID, "redpanda") {
			t.Errorf("matchesRedpandaRole(%q) = false, want true", roleID)
		}
	}
}

func TestMatchesRedpandaRoleHonorsCommonPrefix(t *testing.T) {
	if !matchesRedpandaRole("acmeThing", "acme") {
		t.Error(`matchesRedpandaRole("acmeThing", "acme") = false, want true`)
	}
	if matchesRedpandaRole("acmeThing", "redpanda") {
		t.Error(`matchesRedpandaRole("acmeThing", "redpanda") = true, want false`)
	}
}

func TestRoleIDFromName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			"qualified project role",
			"projects/hallowed-ray-376320/roles/RedpandaAgentd15gpcm3m3s60hr09300",
			"RedpandaAgentd15gpcm3m3s60hr09300",
		},
		{"bare id", "RedpandaAgentd15gpcm3m3s60hr09300", "RedpandaAgentd15gpcm3m3s60hr09300"},
		{"unseparated input returned unchanged", "roles/editor", "roles/editor"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := roleIDFromName(tt.in); got != tt.want {
				t.Errorf("roleIDFromName(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// The sweeper never writes a file and never starts a process, so the key
// cannot reach the disk through a path TestRunKeepsTheKeyOffDisk does not
// exercise. A denylist of writers kept missing one (os.Root methods,
// syscall.StartProcess, x/sys), so this is an allowlist: every import and
// every os function the package uses must be named here, and a new one is
// admitted only after a reader has checked that it cannot write or spawn.
func TestSweeperWritesNoFiles(t *testing.T) {
	files, paths := parseSweeper(t)
	allowedImports := map[string]bool{
		"context": true, "encoding/base64": true, "flag": true, "fmt": true, "os": true,
		"strings": true, "sync": true, "time": true,
		"cloud.google.com/go/compute/apiv1":               true,
		"cloud.google.com/go/compute/apiv1/computepb":     true,
		"cloud.google.com/go/container/apiv1":             true,
		"cloud.google.com/go/container/apiv1/containerpb": true,
		"cloud.google.com/go/storage":                     true,
		"github.com/fatih/color":                          true,
		"google.golang.org/api/iam/v1":                    true,
		"google.golang.org/api/iterator":                  true,
		"google.golang.org/api/option":                    true,
	}
	allowedOS := map[string]bool{"Exit": true, "Getenv": true}
	for file, fset := range files {
		for _, imp := range file.Imports {
			if imp.Name != nil && (imp.Name.Name == "." || imp.Name.Name == "_") {
				t.Errorf("%s: import %s is a dot or blank import, which hides the package from these checks", fset.Position(imp.Pos()), imp.Path.Value)
			}
		}
		for name, path := range paths[file] {
			if !allowedImports[path] {
				t.Errorf("%s: import %q is not in the allowlist; add it only if it cannot write a file or start a process", fset.Position(file.Pos()), path)
			}
			if path == "os" && name != "os" {
				t.Errorf("%s: os is imported as %s", fset.Position(file.Pos()), name)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && paths[file][pkg.Name] == "os" && !allowedOS[sel.Sel.Name] {
				t.Errorf("%s: os.%s is not in the allowlist", fset.Position(sel.Pos()), sel.Sel.Name)
			}
			return true
		})
	}
}
