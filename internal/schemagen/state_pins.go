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
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// StatePinPolicy is the state_pins block of codegen.yaml: the yaml state pins
// that deliberately differ from the one the generator picks. A disagreement
// with no entry fails generation, so a new one cannot pass as one of these.
type StatePinPolicy struct {
	Entries []SecretsEntry

	used map[string]bool
}

// LoadStatePinPolicy reads the state_pins block of the codegen.yaml at path.
// A file with no block is an empty policy; a missing file is an error, since
// an empty policy would hide a wrong path.
func LoadStatePinPolicy(path string) (*StatePinPolicy, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	var doc struct {
		StatePins yaml.Node `yaml:"state_pins"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	policy := &StatePinPolicy{}
	if doc.StatePins.Kind == 0 {
		return policy, nil
	}
	block, err := yaml.Marshal(&doc.StatePins)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(block))
	dec.KnownFields(true)
	if err := dec.Decode(&policy.Entries); err != nil {
		return nil, fmt.Errorf("%s: state_pins: %w", path, err)
	}
	for _, e := range policy.Entries {
		if e.Schema == "" || e.Path == "" || strings.TrimSpace(e.Reason) == "" {
			return nil, fmt.Errorf("%s: every state_pins entry needs a schema, a path and a reason, got %+v", path, e)
		}
	}
	return policy, nil
}

func (p *StatePinPolicy) allows(schema, path string) bool {
	if p == nil {
		return false
	}
	for _, e := range p.Entries {
		if e.Schema == schema && e.Path == path {
			if p.used == nil {
				p.used = map[string]bool{}
			}
			p.used[e.String()] = true
			return true
		}
	}
	return false
}

// Unused returns the entries for one schema that no disagreement consulted.
func (p *StatePinPolicy) Unused(schema string) []string {
	if p == nil {
		return nil
	}
	var out []string
	for _, e := range p.Entries {
		if e.Schema == schema && !p.used[e.String()] {
			out = append(out, e.String())
		}
	}
	return out
}

// SetStatePinPolicy attaches the acknowledged state-pin disagreements.
func (c *Config) SetStatePinPolicy(p *StatePinPolicy) { c.statePins = p }
