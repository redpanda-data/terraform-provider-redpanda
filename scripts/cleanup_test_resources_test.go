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
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestCloudEnvironment(t *testing.T) {
	for _, env := range []string{"pre", "prod"} {
		if got := cloudEnvironment(env); got != env {
			t.Errorf("cloudEnvironment(%q) = %q, want %q", env, got, env)
		}
	}
	if got := cloudEnvironment(""); got != "pre" {
		t.Errorf("cloudEnvironment(\"\") = %q, want the preprod default", got)
	}
}

// main exits through log.Fatal, so the test runs it in a child: this test
// binary again, re-entering this test with runMainEnv set. The binary path
// reaches the fixed script through the environment, so no command argument is
// built from data.
const (
	runMainEnv    = "CLEANUP_TEST_RESOURCES_RUN_MAIN"
	sweeperScript = `exec "$CLEANUP_TEST_RESOURCES_BINARY" -test.run='^TestMainDefaultsToPre$'`
)

func TestMainDefaultsToPre(t *testing.T) {
	if os.Getenv(runMainEnv) == "1" {
		os.Args = []string{"cleanup_test_resources", "--dry-run"}
		main()
		return
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", sweeperScript)
	cmd.Env = []string{
		runMainEnv + "=1",
		"CLEANUP_TEST_RESOURCES_BINARY=" + bin,
		"REDPANDA_CLIENT_ID=dummy-client-id",
		"REDPANDA_CLIENT_SECRET=dummy-client-secret",
		// Nothing listens on this proxy, so a sweeper that gets past the
		// environment check fails its first request instead of reaching
		// Redpanda Cloud.
		"HTTPS_PROXY=http://127.0.0.1:9",
		"HTTP_PROXY=http://127.0.0.1:9",
	}
	outBytes, err := cmd.CombinedOutput()
	out := string(outBytes)
	if !strings.Contains(out, "Connecting to Redpanda Cloud (pre)") {
		t.Fatalf("sweeper with REDPANDA_CLOUD_ENVIRONMENT unset did not target pre (%v):\n%s", err, out)
	}
}
