# schemagen

YAML-driven proto-to-schema generator. `redpanda/resources/<r>/schema.yaml` plus the pinned proto descriptors (`internal/buf_dependencies.yaml`) produce `schema_*_gen.go`, `proto_validator_gen.go`, and the model `*_gen.go` / `conv_gen.go` files. Invocations are registered in `redpanda/resources/schemagen.go`; `task generate:models` runs enumgen first, then this.

## Directives are the contract

`config.go` is the source of truth: the `Config`, `APIConfig`, `RPCConfig`, and `FieldConfig` struct tags are the complete set of yaml keys, and unknown keys are rejected. Do not learn directives from `README.md` or older yaml; grep the struct.

Reach for them in this order, and stop at the first that fits:

1. Shape: `required`, `optional`, `computed`, `computed_only`, `sensitive`, `write_only`, `default`, `minimal_default`, `validator`, `plan_modifiers`.
2. Presence and drift: `has_presence`, `flatten_from_prev`, `empty_is_null`, `echo_unwrap`.
3. Naming and lifecycle: `rename`, `deprecated` + `deprecation_message`, `exclude`, `todo`, `synthetic`, `extra`, `force_type`, `element_type`.
4. Conversion escape hatches: `flatten_via`, `expand_via`, `from_proto`, `expand_proto_name`, `flatten_skip`, `expand_skip`, `proto_only`, `updatable_out_of_band`.
5. Hooks on the `api` block (`pre_validate_hook`, `post_expand_hook`) only when no per-field directive can express it.

Deprecation aliases have no directive; they are built from `proto_only` + `from_proto` + `flatten_via` by hand.

## Retiring an attribute: tombstone, do not exclude

Terraform ignores an unknown key inside a nested attribute, so `exclude: true` on a nested field that a release already shipped makes existing configs silently lose it. Keep the field as a tombstone: `synthetic: true`, `optional: true`, a `deprecation_message` naming the replacement, and `fields:` whose leaf names and `type:` match the released schema so the old config still parses. Then make it fail at plan:

- Field still on the proto: `synthetic` alone. The generated conversion still expands it, so the control plane's `buf.validate` CEL rule fires through `proto_validator_gen.go` with the API's own message. `shadowlink` `shadow_schema_registry_api.tls_settings.tls_file_settings` is the example.
- Field never on the proto: add `extra: true`, `deprecated: true`, and a hand `validator:` that rejects any non-null value with the migration text. `serverlessprivatelink` `cloud_provider_config` is the example.

Do not combine `extra`/`deprecated` with a proto-backed field: `merger.go` appends the synthetic attribute next to the proto-derived one instead of replacing it, and generation aborts with `no lifecycle declared` on the proto copy. Pin every tombstone with a plan-time `ExpectError` integration test; the schema golden cannot tell a deliberate removal from an accidental one.

## Rules the generator encodes

- Descriptions come from `internal/apidesc` (`data/apidescriptions.yaml`). A yaml `description:` is rejected. Terraform-only fields use the tables in `descriptions.go`.
- `RequiresReplace` is derived from the update RPC's mask contract (`mask_contract.go`, `writeshape.go`), never from proto `IMMUTABLE` annotations. `updatable_out_of_band` is the opt-out for fields mutated by a side RPC.
- A nested user-settable leaf the update payload does not carry is generated with `RequiresReplace` (`deriveNestedRequiresReplace`), and a yaml `plan_modifiers` entry restating it fails generation. Nothing is derived where the update payload shares the read message, on a block, or under `updatable_out_of_band`; a `RequiresReplace` stated there is a yaml decision. A leaf whose yaml states any modifier besides a `UseStateForUnknown` pin (a conditional replace, a write-once rule, `None`) gets no derived marker and fails generation, since its other edits would reach an update that cannot carry the leaf.
- A settable leaf the update payload carries as `IMMUTABLE` with no plan modifier guarding a change is reported as `INFO immutable` (`reportImmutableOnUpdate`). Nothing is derived: the API takes the first value in place and rejects a later one, so the guard is a write-once modifier chosen in yaml, never a plain `RequiresReplace`.
- Plan modifiers emit `UseStateForUnknown` before `RequiresReplace`; the framework nulls unknowns first, and the reverse order arms a replace on every plan.
- Every attribute whose final plan modifiers force replacement gets `utils.ReplacementWarning` appended to its description, after the validator sentences; a conditional modifier appends its registry entry's `docSentence` instead. Hand-written schemas append the same constant themselves, and `TestReplacementWarnings` in package `redpanda` fails on any resource that drifts.
- A `oneof` arm the user selects is never `Computed`: a yaml `computed: true` or state pin on one fails generation (`checkOneofArmOverrides`).
- `google.api.field_behavior = OUTPUT_ONLY` is read from the create and update payload messages only, which is where it decides a field inside a message the read and write shapes share (`WriteShapeIndex.OutputOnly`). The same marking on the read message is ignored: cloudv2 marks `Cluster.http_proxy` and `Network.cloud_provider_access_id` `OUTPUT_ONLY` while the payloads accept them.
- `resolvePayload` is the only answer to which message an RPC writes and `walkPayload` the only walk over it. Every `field_behavior` value is kept per payload path (`CreateBehavior`, `UpdateBehavior`); a new per-path fact is a new reader on `WriteShapeIndex`, never another walker.
- A proto-backed attribute the API accepts no value for is server-owned and is generated computed-only with no lifecycle statement: one on no write payload, one every carrying payload marks `OUTPUT_ONLY`, and an identity field only the update payload carries. A `computed_only` that restates this fails generation. A `computed_only` on a field the payload accepts is the schema declining to expose it and passes silently, so it carries a comment saying why.
- `Required` comes from the create payload: a `REQUIRED` field_behavior or a `buf.validate` required rule on the payload field (`CreateRequired`). A yaml `required: true` that restates it fails generation; one on a field the payload does not require is the schema asking for more than the API and passes. A rule on the read message makes nothing `Required`. A yaml `optional` or `computed` on a required payload field still wins and is reported as an `INFO required` finding, since the schema is then looser than the API. An `extra` attribute and a child of an `echo_unwrap` list reach their payload path only once the yaml is applied, so their `required` stays in yaml.
- Secrets are checked, not trusted to yaml (`secrets.go`). A leaf a write payload marks `INPUT_ONLY` is generated `Sensitive`, and a `sensitive: true` restating that fails generation. Generation also fails on any non-boolean leaf named like a secret that is not `Sensitive`, server-issued and datasource leaves included, on a `write_only` leaf that is not `Sensitive`, and on a settable `INPUT_ONLY` secret nothing carries from prior state. The generated carry-over reaches a nested leaf three containers down; a top-level one needs `flatten_from_prev`, `flatten_skip` or `flatten_via`.
- The name check is the only guard for a secret the proto leaves unmarked, and it cannot see one with a neutral name such as pipeline `config_yaml`: that kind is held by its yaml `sensitive` and the schema golden alone.
- Exceptions to the secret checks live under `secrets:` in `redpanda/resources/codegen.yaml`, each with `schema` (the `api_schema`), the payload `path` and a `reason`. Add one only when the attribute is not secret material or the resource package carries it by hand; an entry that excuses nothing fails generation. Never add one to get a new field through: mark the field `sensitive` instead.
- Declaring a server-owned attribute user-settable fails generation; `updatable_out_of_band` is the exemption when a side RPC writes it.
- A new upstream field still needs a yaml entry or `todo:` before it ships, server-owned or not; an empty entry (`name: {}`) is enough for a server-owned one.
- A resource attribute the API accepts with no lifecycle stated fails inside `Merge` (`no lifecycle declared`), so a test fixture declares one for every settable field; `declareLifecycle` in `writeshape_test.go` fills them in.
- A field the server defaults is `Optional` + `Computed` + `UseStateForUnknown`, not `Optional` with a flatten workaround.
- `merger.go` returns errors as a hard failure for `cmd/schemagen`; warnings are printed and must be read, never silenced. A check that fires on no schema is an error, not a warning: the warnings left are `todo`, `apidesc`, `uncovered` and `golden`.
- A yaml state pin (`UseStateForUnknown`, `UseNonNullStateForUnknown`) equal to the one the generator adds fails generation. The generator adds one only to a computed attribute with no default, so the same pin on an attribute with a `default` or on a non-computed one is the only pin there and passes. A top-level `RequiresReplace` the mask contract already derives fails the same way. A pin listed beside another modifier is never judged redundant.
- A yaml state pin that differs from the generator's pick fails generation unless `state_pins:` in `redpanda/resources/codegen.yaml` acknowledges it with `schema`, `path` and a `reason`; an entry that excuses nothing fails too. Add one only when null is a settled value the plan must carry.
- `applyFieldConfig` is the only place a yaml shape directive (lifecycle, `force_type`, `plan_modifiers`, `sensitive`, `write_only`, `default`, `validator`, `flatten_skip`) is applied to an attribute, proto-backed or Terraform-only, and holds the only state-modifier diagnosis. `syntheticToSchemaAttr` builds the bare attribute from `type` and `element_type` and then calls it; a new shape directive goes in `applyFieldConfig`, never in a second copy. `fields` under a Terraform-only attribute whose type holds no nested attributes fails generation.
- An attribute's yaml entry comes from `entryFor` and its payload name from `writeKey` (`attr_resolve.go`). No pass indexes a fields map by attribute name: yaml is keyed by proto name, so a renamed attribute misses or lands on another field's entry. `from_proto` belongs to `extra` attributes only and fails generation on a proto-backed one.
- Every non-fatal finding goes through `cfg.Diagnostics()` (`diagnostics.go`) as `Warnf` or `Infof` with a code naming the check; tests assert on the collected entries. A failing check that holds the merge context uses `mc.errorf`; one that only holds the collector uses `Errorf`, which `Merge` returns and `cmd/schemagen` exits on. `TestNoDiagnosticBypassesTheCollector` fails on a direct write to a standard stream or a warning-shaped `log` call.
- A proto field with no yaml entry fails generation on every schema type once the schema's golden exists; datasources default undeclared fields to computed, so without this an unreleased upstream field ships on the next pin bump. `todo:` or `exclude:` is the explicit decision; `-todo` writes the placeholders.

## Tests

- `testdata/*.golden` pin generator output; `go test ./internal/schemagen/ -run TestFlattenExpandGolden -update-golden` rewrites them and needs explicit approval first, like every golden.
- `redpanda/resources/testdata/` holds the schema goldens checked by `redpanda/resources/schema_golden_test.go`.
- After any change here: `task generate:models`, then review every `*_gen.go` diff before committing.
