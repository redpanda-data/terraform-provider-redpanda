# Review policy

How code review works in this repo: `/review` (`.claude/skills/review/SKILL.md`) runs `reviewer` agents (`.claude/agents/reviewer.md`) as finders and verifiers through one `Workflow` script, so the fan-out is deterministic and no model sits in the coordinator seat. The rules a change is judged against live in `CLAUDE.md` and the skills. This file says what a finding is, which angles every review covers, how candidates are verified, and how the result is reported.

## Posture: recall first, then verify

A review has two jobs, done by different agents. Finders surface every candidate they can attach a concrete failure scenario to, including ones they only half believe. Verifiers decide. A finder that quietly drops a suspicion because it is "probably fine" is the main way real bugs reach the humans, so finders never self-filter on certainty.

The first review of a branch covers the whole change: every commit against `main`, plus the working tree. A re-review after a fix round is incremental: one fix-confirmation finder re-judges every prior finding on the new head, and the angle finders take the branch diff restricted to the files that changed since the last reviewed head, each file's whole change rather than the delta hunks. A rebase onto a moved base, or the user typing `full`, makes it a whole-change pass again. Finders re-reading files no fix touched found nothing new after the first pass and cost most of every re-review.

Lines the diff did not touch are in scope when they sit in a function the diff did touch. The change re-exposes them.

## Finder angles

Each angle is one finder, run independently. No angle's conclusion suppresses another's. A line that two angles reach by different routes keeps both entries until dedup, and the entry that survives dedup carries the name of every angle that raised it.

### Roster

This table is the only place an angle's trigger, tier, and category are stated. The skill reads them from here: the trigger decides whether the angle runs, the tier says whether the angle carries repo-specific knowledge (the model comes from the level, not the tier), and the category decides whether a candidate is verified and how it ranks. Adding an angle is one row here and one definition below.

| Angle | Runs when | Tier | Category |
|---|---|---|---|
| A. Hunk read | always | generic | `correctness` |
| B. Removed behaviour | always | generic | `correctness` |
| C. Callers and callees | always | generic | `correctness` |
| D. Language and framework pitfalls | always | generic | `correctness` |
| E. Wrappers and adapters | the diff adds or changes a wrapper, adapter, or pool around another type | generic | `correctness` |
| F. Schema contract | a `schema.yaml`, a `*_gen.go`, or a hand-written resource, datasource, action, or provider schema changes | repo | `schema-contract` |
| G. Fakes and fixtures | anything under `internal/testutil/` or any `*_test.go` changes | repo | `fakes-fixtures` |
| H. External contracts and environment | the diff touches environment variables, credentials, HTTP or gRPC clients, retries, timeouts, or a cloud SDK | repo | `external-contract` |
| I. Stated versus actual behaviour | always | repo | `stated-behaviour` |
| J. Fake parity | anything under `internal/testutil/mock/fakes/` changes, or a resource's or datasource's `schema.yaml`, hand-written CRUD, plan modifiers, or model conversion changes | repo | `fakes-fixtures` |
| S. Security | always | repo | `security` |
| Conventions | always | cleanup | `conventions` |
| Cleanup | always | cleanup | `reuse`, `simplification`, `efficiency`, `altitude` |

"Runs when" is judged from the changed-file list and the diff, so that no agent is spent on an angle with nothing to examine. J's trigger includes resource changes that leave the fake alone because the fake for that resource is then the oracle the change is tested against. S has no trigger because a credential sink arrives inside changes that are about something else: a test lane, a task file, a log line.

The correctness categories are `correctness`, `schema-contract`, `fakes-fixtures`, `external-contract`, `stated-behaviour`, `security`, and `secrets` (the mechanical pre-check below). The cleanup categories are `conventions`, `reuse`, `simplification`, `efficiency`, and `altitude`.

### Generic

- **A. Hunk read.** Every hunk, line by line, then the whole function around it. For each line: which input, state, ordering, or platform makes it wrong? A condition that is inverted or tests the wrong thing, a boundary off by one, nil dereference on a path the surrounding code shows is reachable, swallowed errors, wrong variable after copy-paste, a check against zero that should be a check for absence.
- **B. Removed behaviour.** For every deleted or replaced line, name the invariant it enforced and find where the new code re-establishes it. A guard, an error path, a validation, or a test with no successor is a candidate.
- **C. Callers and callees.** For every changed function, find its callers and check each against the new precondition, return shape, error, or ordering. Then check the callees: does another change in the same diff make a call unsafe?
- **D. Language and framework pitfalls.** Go: nil-map write, loop-variable capture, shadowed `err`, pointer to range variable, mutex scope. terraform-plugin-framework: `ValueBool()`/`ValueString()` on an unknown value return the zero value, so a flag fed from another resource's output is silently false at plan time; `Read` has no config, only prior state; `Configure` runs during validate with nil `ProviderData`; a plan modifier runs only on configs the validators accept; `UseStateForUnknown` carries stale values after a replace.
- **E. Wrappers and adapters.** A new or changed type that wraps another (connection pool, client wrapper, retrying transport, logging writer) forwards every method the callers use and delegates to the inner value rather than reaching back through a global or a registry.

### Repo-specific

- **F. Schema contract.** For every attribute the diff adds or changes, open the proto in `../cloudv2` or `../console` and compare the read, create, and update messages: writability comes from the write shapes, not from the field name or `field_behavior`. Open the resource's public API read mapper (`../cloudv2/apps/public-api-go/internal/services/<service>/v1/mapper.go`) for every nested message: one the mapper builds unconditionally is always present on read, so its attribute is Required or Optional+Computed, never plain Optional. Mappers differ per resource for the same message; check the one for the resource in the diff. `oneof` arms are not `Computed` when the user picks them. `RequiresReplace` is present exactly on create-only fields. A retired nested attribute keeps a deprecated tombstone that fails at plan (see `internal/schemagen/CLAUDE.md`).
- **G. Fakes and fixtures.** For every change under `internal/testutil/mock/fakes/`, compare what the fake stores and returns against the read mapper field by field: a fake that echoes the create request where the control plane synthesizes a status block, a default, or an unconditional nested message lets a broken provider pass. A fake that rejects what the backend accepts, or accepts what it rejects, is a candidate. For every test change, ask what state the fixture models and whether production can produce it. A diagnostic an earlier gate makes unreachable is a candidate: it reads as coverage. A deleted or skipped test is a candidate unless the change explains it.
- **H. External contracts and environment.** The provider is correct only relative to systems it does not own. For auth and cloud-credential changes: the semantics of the Terraform provider users run alongside (azurerm, google, aws) for the same environment variables, including precedence between the two naming families and what a managed runtime injects (AKS workload-identity webhook, GitHub Actions OIDC endpoints, Cloud Shell). For tags, status fields, and defaults: what the control plane has started writing since the branch was cut (`git log` in `../cloudv2` on the mapper and service). For retries and timeouts: what the backend returns in the failure mode being handled. Fetch the upstream source with `curl -s` against the raw GitHub file and quote it; a claim about another system's behaviour without a quote is PLAUSIBLE at best.
- **I. Stated versus actual behaviour.** Every promise in the diff is a claim to test: template and docs text, schema descriptions, error and diagnostic messages, comments, commit bodies, and the PR description. Trace each promise to the code path that honours it, and name the configuration or environment where it does not hold.
- **J. Fake parity.** The fake is the control plane for every integration test, so a change is only as proven as the fake is faithful. G judges what the diff did to the fake; J judges the fake the change relies on, whether or not the diff touched it. For every RPC the changed resource calls (create, read, update, delete, list), walk the real request path in `../cloudv2` or `../console` end to end (public API service and mapper, then the control-plane defaulter and validators) and compare it with the fake's handler, on create and on update separately. Report each divergence in either direction: a default or derived value the backend computes and the fake echoes or omits; a request the backend rejects and the fake accepts, or the reverse; a request the backend accepts and silently changes, which the fake rejects or stores verbatim; an error with a different gRPC code or message; a validation the backend runs before persisting that the fake runs after mutating its stored record; a rule gated on an organization feature flag or permission that the fake keys on something else or has no knob for; update-mask semantics, including what an unset or zero value under the mask does. Name the backend state a `Seed`-style shortcut skips. Quote the backend `file:line` and the fake `file:line` for each, say which commit of the backend was read against the pin in `internal/buf_dependencies.yaml`, and say for each whether a broken provider would pass or a correct provider would fail.
- **S. Security.** The provider carries credentials for the control plane and three clouds, and its CI holds the same ones, so follow each secret to where it lands. For every value the diff reads, passes, or stores that is a credential (client secret, bearer or agent token, password, private key, service-account JSON, licence, signing key), list its sinks and report each one a third party can observe. Sinks: a command line (a `-var`, a flag, a Taskfile `{{.VAR}}` template, which Task echoes after expansion; Terraform logs its own `CLI args` under `TF_LOG`); a log at any level, including `tflog` fields, forwarded plugin or subprocess output, and an error or diagnostic that formats a request, a config struct, or a URL carrying userinfo or a query token; Terraform state and plan (an attribute holding a secret without `Sensitive`, or a sensitive value copied into an ID, a non-sensitive attribute, or an output); a file (temp file, cache, artifact, golden, test log) and its mode; a CI step or task (`TF_LOG`, `TF_ACC_LOG`, `TF_ACC_LOG_PATH`, `set -x`, a go-task `set:` list carrying `x`, `env`, or a debug flag in a step that holds credentials; Buildkite redacts by variable name only and never redacts artifacts). Then the paths around the secret: a bearer token sent to a host taken from config, state, or a server response rather than the configured endpoint; TLS verification or a credential check weakened or made skippable; user or server input reaching `exec`, a shell string, a file path, or a template unescaped; a fake that returns what the backend masks, or ignores the bearer. Then what the change trusts: a new or moved dependency, a `replace`, an unpinned CI plugin, image, or download with no checksum, `curl | sh`, a release or signing step and the labels that trigger it; a widened grant under `.claude/` (tool allowlists, hooks, settings) or a CI permission. Real organization, cluster, subscription, or account identifiers and emails in tests, fixtures, examples, or docs. Whether credential precedence matches the other providers is angle H; this angle asks who else can read or use the secret. Report by path and line, never by value.

  For task files, scripts, the pipeline and the env template (`Taskfile.yml`, `.tasks/`, `.buildkite/`, `scripts/`, `taskw`, `.env.example`) this angle applies the following checklist; every miss is a `secrets` finding by path and line, never by value.
  - **Credential path.** A credential reaches a tool through the environment, stdin or a mode-600 file. Never argv, and never a `{{.VAR}}` in a task's command body, `desc`, `status` or `precondition`: go-task echoes each of those after expansion, and argv shows in process lists. The complete list of argv exceptions: the byoc plugin takes `--cloud-api-token` and `--client-secret` by its own contract (`redpanda/utils/byoc.go`), and `scripts/azure-oidc-byoc.sh` passes its per-run stub token as `-request-token` to a stub bound to 127.0.0.1. Any other credential on argv is a finding.
  - **Log ceiling.** No task file, pipeline step or script sets `TF_LOG`, `TF_ACC_LOG`, `TF_LOG_PATH`, `TF_ACC_LOG_PATH` or `TF_LOG_PATH_MASK`, except the one `default "WARN"` declaration at the top of a task file and the lines that pass the caller's `TF_LOG` through unchanged (`{{.TF_LOG}}`, `${TF_LOG:-WARN}`). No shell tracing: `set -x`, `set -o xtrace`, `bash -x`, go-task `set: [x]`, `SHELLOPTS`, `PS4`, `BASH_XTRACEFD`. Why: a task that runs `terraform` directly logs the CLI's argv at INFO and above. In the `go test` lanes terraform-exec blanks `TF_LOG` for the CLI and `TF_ACC_LOG` or `TF_ACC_LOG_PATH` drives it instead, at TRACE when only the path is set, while `TF_LOG` raises the provider's own tflog output, forwarded byoc plugin output included. The job log keeps all of it. A louder level for one local run is a variable on the command line (`task test:network TF_LOG=DEBUG`), never a line in a file.
  - **Check one, the grep.** `grep -nE 'TF_(ACC_)?LOG|\bset [-+][a-zA-Z]*x\b|-x\b|xtrace|SHELLOPTS|PS4=|BASH_XTRACEFD' Taskfile.yml .tasks .buildkite scripts taskw .env.example`. A line is clean only when it is the WARN default or an unchanged pass-through; every other hit is a finding, and a bare `-x` hit on a shell invocation (`bash -o pipefail -x`, `bash +e -x`, `set +e -x`) is a finding like the others; a `-x` that is a file test (`test -x`, `[[ -x`) is clean.
  - **Check two, the canary dry run.** For every task the diff adds or changes, export a canary value for each credential variable named in the `env:` blocks of `.tasks/*.yml` and the pipeline (`REDPANDA_CLIENT_SECRET`, `GOOGLE_CREDENTIALS_BASE64`, `ARM_CLIENT_SECRET`, `AZURE_CLIENT_SECRET`, `AWS_SECRET_ACCESS_KEY`, `GPG_PRIVATE_KEY`, `PASSPHRASE`, `GITHUB_TOKEN`, `BUILDKITE_API_TOKEN`; derive the list from the files, not from this sentence), run `task --dry -v <task>` and grep the output for the canaries. A canary in the output is a finding naming the task and the line go-task printed.
  - **Release credentials** are exported for the release command only; CI runs no release step and holds none. A release credential reaching a pipeline step is a finding.

### Cleanup

- **Conventions.** A `CLAUDE.md` rule the diff breaks, with the rule and the line both quoted. No preferences the files do not state. The personal `~/.claude/CLAUDE.md` is out of scope: a committed review must not depend on one maintainer's private rules.
- **Cleanup.** One pass for what the change costs to keep. Each candidate takes one of four categories, names the replacement, and states the cost in terms of what a maintainer or a user pays; a cost that cannot be stated that way is not a candidate.
  - `reuse`: code that rebuilds a helper the repo already has. Name the helper and its path.
  - `simplification`: derivable state, near-duplicate copies, dead code left behind, nesting that a guard clause removes. Name the simpler form.
  - `efficiency`: repeated I/O, sequential work that is independent, blocking work added to provider startup or to every Configure. Name the cheaper form.
  - `altitude`: a special case layered on shared code where a change to the mechanism would have fixed the class. Name the deeper fix.

  When the code being weighed can also fail or change behaviour, report that as a `correctness` candidate and let the verifier judge it. Work done eagerly for a path the user disabled is the usual case: it reads as a small allocation and it is a new way for the disabled path to error.

## Mechanical pre-check

Before any angle runs, the orchestrator lists the changed files and `git ls-files` for secret-shaped paths: `.env*`, `*.pem`, `*.key`, `*.p12`, `*.pfx`, `*.jks`, `*.tfvars`, anything under `secrets/` or `credentials/`, and JSON or YAML named `*credentials*` or `*service-account*`. Names ending in `.example`, `.sample`, `.tmpl`, or `.dist` are templates and do not count. Source files whose names merely contain `secret` or `token` (the `redpanda_secret` resource, the token source) are provider code. A hit is the first finding, by path only, with no content read. Finders also report any credential-shaped literal (key, bearer token, client secret, private key, cloud account ID, real org or cluster ID) by path and line, never by value.

When the changed files include `Taskfile.yml`, anything under `.tasks/`, `.buildkite/` or `scripts/`, `taskw` or `.env.example`, the orchestrator runs the two mechanical checks of angle S's task and pipeline checklist (the log-token grep over the changed files, then the canary dry run of every task the diff adds or changes) and turns each hit into a `secrets` finding before any angle runs, by path and line, never by value.

## Verification

Candidates pointing at the same file and line are deduplicated; the entry with the fuller scenario survives, with the angles of the entries it absorbed, and the absorbed summaries travel with it as alternates so a second mechanism on the same line still reaches the verifier. Each survivor in a correctness category goes to one verifier. A cleanup-category candidate changes no code path, so at `low` and `standard` it is reported unverified and marked so; `high` verifies it too. A verifier returns exactly one verdict:

- **CONFIRMED.** The verifier names the state under which it fires and what goes wrong, and quotes the line. Reproducing it by running code (a scratch `go test`, `go run`, or an integration-tier run) is the strongest form and is recorded with the command.
- **PLAUSIBLE.** The mechanism is real; the trigger depends on timing, environment, or configuration the verifier could not pin down. The verdict names the observation that would settle it.
- **REFUTED.** Only with proof constructible from the code: the quoted line says otherwise, a type or invariant makes it impossible, a guard elsewhere in this diff handles it, or it has no observable effect.

PLAUSIBLE is the default whenever the state can occur in practice: a race, a nil on a seldom-taken but reachable path, an unknown value at plan time, a retry storm, a lost anchor in a pattern. "Speculative" and "depends on runtime" are not grounds to refute.

Reading the code carefully is not verification of a semantic claim about a framework or an external system. A claim that a framework method behaves some way is CONFIRMED by running it or quoting its source, not by reasoning about it.

A disclosure claim is CONFIRMED by quoting the line that prints the value, or by running the path with a canary string in place of the secret and finding the canary in the output. Never with a real credential.

## Ranking and filters

Secrets first. Then the correctness categories over `conventions` over the other cleanup categories. Within a group, by blast radius: a disclosed or misdirected credential, then silent wrong state or data loss, then a failed apply, then a wrong plan or diagnostic, then everything else.

Drop only: duplicates, REFUTED verdicts, style preferences no file states, and behaviour changes the PR description declares as intended. Something the linter or `task docs` would also catch still stands if it is a real defect; note the gate that would have caught it.

## Report

The orchestrator reports through the `ReportFindings` tool, one call, most severe first: `file`, `line`, `summary` (one sentence, the defect), `short_summary` (at most 60 characters, the claim only), `failure_scenario` (inputs and state, then the wrong outcome; for cleanup, the concrete cost), `category` (one from the roster, or `secrets`), and `verdict`. Paths are repo-relative.

After the call, the reply restates each finding on one line as `path:line, summary [angles]`, where the bracket lists every angle that raised it, and names the level the review ran at. It closes with one line of counts: finders run, raw candidates, candidates after dedup, verified, kept, refuted, unverified, verifiers that returned no verdict. The angles and the counts are what show whether an angle earns its agent, so a report without them is incomplete.

No praise, no summary of what the PR does, no list of things found clean: a clean list established by reading certifies nothing. An empty review is reported as an empty findings call plus the counts line.
