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

package hooks

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// pemLines is the body of a throwaway key: the lines a leaked PEM would show.
var pemLines = []string{
	"MIIEvAIBADANBgkqhkiG9w0BAQEFAASCBKYwggSiAgEAAoIBAQCU/ENfSz0sok+n",
	"57bwYJhBfvhc6Bf9P60mut+cO0a+VkKvFgbhDEZQVa/S9oNl294DJmkBWOSQFyy7",
	"miOs4tzexRYYHMt9H3AdFdmZdQHh8DCclxO/2+Au1MF2QrR+3irdTIvmjCC2ZqyJ",
}

func serviceAccountJSON() (encoded, escapedKey string) {
	escapedKey = "-----BEGIN PRIVATE KEY-----\\n" + strings.Join(pemLines, "\\n") + "\\n-----END PRIVATE KEY-----\\n"
	j := `{
  "type": "service_account",
  "project_id": "redaction-canary-project",
  "private_key_id": "243c0666ade58f5e6fd551c5cf700385c17381da",
  "private_key": "` + escapedKey + `",
  "client_email": "redaction-canary@redaction-canary-project.iam.gserviceaccount.com"
}`
	return base64.StdEncoding.EncodeToString([]byte(j)), escapedKey
}

type hookRun struct {
	out      string
	err      error
	redacted []string
}

func runPreCommand(t *testing.T, env map[string]string, stubFails bool) hookRun {
	t.Helper()
	dir := t.TempDir()
	hook, err := os.ReadFile(filepath.Join("..", "..", ".buildkite", "hooks", "pre-command"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pre-command"), hook, 0o600); err != nil {
		t.Fatal(err)
	}
	bin, err := filepath.Abs(filepath.Join("testdata", "stub-agent"))
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "redacted.log")
	cmd := exec.CommandContext(t.Context(), "bash", "pre-command")
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "STUB_LOG=" + log}
	if stubFails {
		cmd.Env = append(cmd.Env, "STUB_FAIL=1")
	}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	var redacted []string
	if data, readErr := os.ReadFile(filepath.Clean(log)); readErr == nil {
		redacted = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	return hookRun{out: string(out), err: err, redacted: redacted}
}

func TestPreCommandSkipsAnUnsetCredential(t *testing.T) {
	r := runPreCommand(t, nil, false)
	if r.err != nil {
		t.Fatalf("hook failed with nothing to register: %v\n%s", r.err, r.out)
	}
	if len(r.redacted) != 0 {
		t.Errorf("registered %d values with the credential unset", len(r.redacted))
	}
}

func TestPreCommandRegistersTheKeyAndItsDecodedForms(t *testing.T) {
	encoded, escapedKey := serviceAccountJSON()
	r := runPreCommand(t, map[string]string{"GOOGLE_CREDENTIALS_BASE64": encoded}, false)
	if r.err != nil {
		t.Fatalf("hook failed: %v\n%s", r.err, r.out)
	}
	want := append([]string{encoded, escapedKey}, pemLines...)
	got := map[string]bool{}
	for _, v := range r.redacted {
		got[v] = true
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("not registered with the redactor: %.40s...", w)
		}
	}
	if len(r.redacted) != len(want) {
		t.Errorf("registered %d values, want %d (the base64 form, the escaped private_key and each PEM body line)", len(r.redacted), len(want))
	}
	for _, w := range want {
		if strings.Contains(r.out, w) {
			t.Errorf("the hook printed a registered value: %.40s...", w)
		}
	}
}

func TestPreCommandFailsClosedWhenTheRedactorFails(t *testing.T) {
	encoded, _ := serviceAccountJSON()
	r := runPreCommand(t, map[string]string{"GOOGLE_CREDENTIALS_BASE64": encoded}, true)
	if r.err == nil {
		t.Fatalf("hook exited 0 with the redactor failing; the step would run unmasked\n%s", r.out)
	}
	if strings.Contains(r.out, encoded) {
		t.Error("the failure message printed the credential")
	}
}

func TestPreCommandFailsClosedWhenTheKeyDoesNotDecode(t *testing.T) {
	r := runPreCommand(t, map[string]string{"GOOGLE_CREDENTIALS_BASE64": "bm90IGpzb24="}, false)
	if r.err == nil {
		t.Fatalf("hook exited 0 with a credential whose private_key cannot be registered\n%s", r.out)
	}
}
