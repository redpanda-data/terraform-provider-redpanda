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
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// SecretsPolicy is the reviewed list of exceptions to the secret checks. It
// lives in the global codegen config, outside any one schema's yaml, so an
// exception is a visible decision with a reason.
type SecretsPolicy struct {
	// NotSecret acknowledges a settable attribute whose name reads like a
	// secret and is not one.
	NotSecret []SecretsEntry `yaml:"not_secret"`
	// WriteOnlyNotSensitive exempts a write-only attribute that is not
	// Sensitive.
	WriteOnlyNotSensitive []SecretsEntry `yaml:"write_only_not_sensitive"`
	// CarriedByHand names a secret the API never returns whose prior-state
	// carry-over is hand-written in the resource package.
	CarriedByHand []SecretsEntry `yaml:"carried_by_hand"`

	used map[string]bool
}

var secretsListNames = [...]string{"not_secret", "write_only_not_sensitive", "carried_by_hand"}

// SecretsEntry is one exception: the schema's api_schema, the attribute's
// payload path, and why it stands.
type SecretsEntry struct {
	Schema string `yaml:"schema"`
	Path   string `yaml:"path"`
	Reason string `yaml:"reason"`
}

func (e SecretsEntry) String() string { return e.Schema + "." + e.Path }

type secretsList int

const (
	listNotSecret secretsList = iota
	listWriteOnlyNotSensitive
	listCarriedByHand
)

// LoadSecretsPolicy reads the secrets block of the global codegen config.
// A missing file is an error: an empty policy from a wrong path would report
// every exception as a violation with no hint at the cause.
func LoadSecretsPolicy(path string) (*SecretsPolicy, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Secrets yaml.Node `yaml:"secrets"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	policy := &SecretsPolicy{}
	if doc.Secrets.Kind == 0 {
		return policy, nil
	}
	block, err := yaml.Marshal(&doc.Secrets)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(block))
	dec.KnownFields(true)
	if err := dec.Decode(policy); err != nil {
		return nil, fmt.Errorf("%s: secrets: %w", path, err)
	}
	for _, list := range policy.lists() {
		for _, e := range list {
			if e.Schema == "" || e.Path == "" || strings.TrimSpace(e.Reason) == "" {
				return nil, fmt.Errorf("%s: every secrets entry needs a schema, a path and a reason, got %+v", path, e)
			}
		}
	}
	return policy, nil
}

func (p *SecretsPolicy) lists() [][]SecretsEntry {
	if p == nil {
		return nil
	}
	return [][]SecretsEntry{p.NotSecret, p.WriteOnlyNotSensitive, p.CarriedByHand}
}

// allows reports whether list excuses the path, and records that it did.
func (p *SecretsPolicy) allows(list secretsList, schema, path string) bool {
	if p == nil {
		return false
	}
	for _, e := range p.lists()[list] {
		if e.Schema == schema && e.Path == path {
			if p.used == nil {
				p.used = map[string]bool{}
			}
			p.used[secretsListNames[list]+" "+e.String()] = true
			return true
		}
	}
	return false
}

// Unused returns the entries for one schema that no check consulted. An entry
// that excuses nothing is a rename or a fix that left its exception behind.
func (p *SecretsPolicy) Unused(schema string) []string {
	var out []string
	for i, list := range p.lists() {
		for _, e := range list {
			if key := secretsListNames[i] + " " + e.String(); e.Schema == schema && !p.used[key] {
				out = append(out, key)
			}
		}
	}
	sort.Strings(out)
	return out
}

// SetSecretsPolicy attaches the exceptions the secret checks honour.
func (c *Config) SetSecretsPolicy(p *SecretsPolicy) { c.secrets = p }

// SecretsPolicy returns the attached policy, nil when none was loaded.
func (c *Config) SecretsPolicy() *SecretsPolicy {
	if c == nil {
		return nil
	}
	return c.secrets
}

// secretNameParts are the substrings of a path segment that read as secret
// material. The proto marks some secrets INPUT_ONLY and leaves others bare,
// so the name is the only signal for the rest.
var secretNameParts = []string{"password", "secret", "token", "passphrase", "credential"}

// namedLikeSecret also matches a segment that is "key" or ends in "_key": a
// TLS or signing key. A segment that only starts with it, such as key_id,
// names an identifier.
func namedLikeSecret(path string) bool {
	for _, seg := range strings.Split(path, ".") {
		if seg == "key" || strings.HasSuffix(seg, "_key") {
			return true
		}
		for _, part := range secretNameParts {
			if strings.Contains(seg, part) {
				return true
			}
		}
	}
	return false
}

func inputOnly(idx *WriteShapeIndex, path string) bool {
	return idx.CreateBehavior(path).Has(BehaviorInputOnly) || idx.UpdateBehavior(path).Has(BehaviorInputOnly)
}

// deriveSensitive marks every leaf a write payload declares INPUT_ONLY as
// Sensitive: the API takes the value and never returns it. A yaml sensitive
// on such a leaf restates the proto and fails generation.
func deriveSensitive(attrs []SchemaAttr, fields map[string]FieldConfig, idx *WriteShapeIndex, mc *mergeCtx, parentPath string) {
	for i := range attrs {
		a := &attrs[i]
		fc := entryFor(fields, a)
		if !protoBacked(a, fc) {
			continue
		}
		path := joinPath(parentPath, writeKey(a, fc))
		if len(a.NestedAttrs) == 0 && inputOnly(idx, path) {
			if fc != nil && fc.Sensitive {
				mc.errorf("yaml %s: sensitive is redundant — %q is INPUT_ONLY on the write payload and is generated Sensitive without it; remove the key", path, path)
			}
			a.Sensitive = true
		}
		deriveSensitive(a.NestedAttrs, childFields(fc), idx, mc, path)
	}
}

// checkSecrets fails generation on a leaf that looks like a secret and is not
// Sensitive, and on a write-only leaf that is not Sensitive. A server-issued
// value is judged like a user-supplied one, because both sit in state. The
// name is read on the payload path and on the attribute path, so a rename in
// either direction is caught. A boolean carries no secret.
func checkSecrets(attrs []SchemaAttr, fields map[string]FieldConfig, policy *SecretsPolicy, mc *mergeCtx, writePath, attrPath string) {
	schema := mc.resourceLabel
	for i := range attrs {
		a := &attrs[i]
		fc := entryFor(fields, a)
		path, named := joinPath(writePath, writeKey(a, fc)), joinPath(attrPath, a.Name)
		if len(a.NestedAttrs) > 0 {
			checkSecrets(a.NestedAttrs, childFields(fc), policy, mc, path, named)
			continue
		}
		if a.WriteOnly && !a.Sensitive && !policy.allows(listWriteOnlyNotSensitive, schema, path) {
			mc.errorf("secrets %s.%s: write_only without sensitive: every secret carries Sensitive, a write-only one included; add sensitive: true", schema, path)
		}
		if a.Sensitive || a.WriteOnly || a.AttrType == AttrTypeBool {
			continue
		}
		if (namedLikeSecret(path) || namedLikeSecret(named)) && !policy.allows(listNotSecret, schema, path) {
			mc.errorf("secrets %s.%s: named like a secret but not Sensitive: add sensitive: true, or acknowledge it under secrets.not_secret in codegen.yaml with a reason", schema, path)
		}
	}
}

// checkSecretCarryOver fails on a settable secret the API never returns whose
// value the generated flatten does not carry from prior state. Without the
// carry-over the first read after create plans the secret away.
func checkSecretCarryOver(attrs []SchemaAttr, cfg *Config, data *ConversionData) error {
	idx, policy := cfg.WriteShapeIndex(), cfg.SecretsPolicy()
	label := classifierResourceLabel(cfg)
	carried := map[string]bool{}
	for _, p := range data.preservedPaths {
		carried[p] = true
	}
	var missing []string
	var walk func(as []SchemaAttr, fields map[string]FieldConfig, writePath, attrPath string)
	walk = func(as []SchemaAttr, fields map[string]FieldConfig, writePath, attrPath string) {
		for i := range as {
			a := &as[i]
			fc := entryFor(fields, a)
			wp, ap := joinPath(writePath, writeKey(a, fc)), joinPath(attrPath, a.Name)
			if len(a.NestedAttrs) > 0 {
				walk(a.NestedAttrs, childFields(fc), wp, ap)
				continue
			}
			if a.WriteOnly || (!a.Optional && !a.Required) || !inputOnly(idx, wp) {
				continue
			}
			// A top-level leaf has prior state in reach of the generated
			// flatten, which carries it only when the yaml says so.
			if attrPath == "" && fc != nil && (fc.FlattenFromPrev || fc.FlattenSkip || fc.FlattenVia != "") {
				continue
			}
			if carried[ap] || policy.allows(listCarriedByHand, label, wp) {
				continue
			}
			missing = append(missing, label+"."+wp)
		}
	}
	walk(attrs, cfg.Fields, "", "")
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("secrets: %s: INPUT_ONLY and settable with no generated carry-over from prior state — the API never returns the value, so the next read plans it away; list it under secrets.carried_by_hand in codegen.yaml only when the resource package carries it", strings.Join(missing, ", "))
}
