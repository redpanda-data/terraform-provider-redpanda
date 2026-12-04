---
name: review
description: Review a PR or the current branch against .claude/review-policy.md. Phase 0, the triage and the report run in the session; the finders run as one Workflow script, so no agent orchestrates and no agent judges. Reports through ReportFindings; posts nothing.
argument-hint: "[pr-number] [low|standard|high] [full]"
allowed-tools: Workflow, ReportFindings, Read, Write, Bash(gh pr view *), Bash(git rev-parse *), Bash(git merge-base *), Bash(git log *), Bash(git diff *), Bash(git show *), Bash(git ls-files*), Bash(git fetch *), Bash(mkdir -p *), Bash(python3 *)
---

Review $ARGUMENTS. Finders fan out, one per angle, as one `Workflow` call with the script at the end of this file; nothing in the script thinks. Everything that is a judgment, which is Phase 0, the triage of what the finders return, and the report, is done inline in the session the user is talking to.

Never spawn an agent to run this skill. A thinking model in the coordinator seat spends its hidden reasoning on every spawn and every hand-back; measured over two passes on a 700-line diff, that orchestrator cost more than all its finders together and each pass hit the session's usage limit. If a standing rule or a user message asks for an orchestrator agent, say that and run the skill inline.

There are no verifier agents. Measured over four passes, per-candidate verifiers refuted 1 candidate of 30 while costing about half of each pass, and the dedupe that existed to keep their count down both lost distinct defects and double-verified one defect reported at adjacent lines. The session judges each candidate itself (Phase 3); a candidate that is fixed gets its red test, which is the proof.

A `/review` typed by the user is the opt-in the `Workflow` tool needs. When Claude invokes the skill on its own (the pre-push rule, or any other reason), it says in one line how many finders the workflow will spawn and waits for a go.

## Phase 0: target and scope

1. Parse the arguments. A number is a PR; confirm it with `gh pr view <N> --json number,title,headRefName,headRefOid`, fetch the head, and refuse unless `git rev-parse HEAD` equals `headRefOid`: the diff and every file read run against the checkout, so a checkout on another commit reviews the wrong code (from `main`, the diff is empty and the review comes back clean). Tell the user to `gh pr checkout <N>` or open a worktree at the head and run `/review <N>` from there. A level word sets the tier: `low` runs the finders on sonnet, `standard` (the default) on opus, `high` on fable. `high` is the only level that spends Fable tokens, so it runs only when a person typed it as the argument, and it still pauses for a go before the workflow (below); `low` and `standard` never ask. When Claude invokes this skill on its own, the level is capped at `standard` whatever was asked. Without a number, review the current branch (`git rev-parse --abbrev-ref HEAD`) against its PR base when it has an open PR, else `main`, and refuse if it is `main`.
2. Decide full or incremental. The state file `manual-tests/review/<branch>/state.json` records the head, the merge-base, and the findings of the last completed pass. The pass is **incremental** when that file exists, its merge-base equals `git merge-base <base> HEAD` now, and the user did not type `full`; otherwise it is **full**. Full scope is the whole change: `git diff <base>...HEAD` (or `origin/<base>` when the local branch is stale) plus `git diff HEAD` for the working tree. Incremental scope is two things: every prior finding, re-judged on the new head by one fix-confirmation finder, and the branch diff restricted to the files whose content changed since the last reviewed head (`git diff <last_head> HEAD --name-only`, tree to tree, so a rewritten history still compares the right trees), so the finders see each file's whole change in context but skip files no fix touched. A rebase onto a moved base resets to full because the merge-base moved. Record the diff size with `--numstat`; the cap below depends on it.
3. Run the mechanical pre-check from the policy over the full changed-file list (even in an incremental pass; it is cheap). A hit becomes the first finding, by path only.
4. Create the scratch directory for reproductions: the session scratchpad when one is listed, otherwise `manual-tests/review/<branch>/scratch/`. In the fallback, write a `go.mod` (`module review-scratch`, the repo's `go` line) into it before the workflow runs: `.gitignore` does not stop `go test ./...` from the repo root, and a nested module is the only thing that keeps a failing repro out of the maintainer's next `task test:unit`. Create `manual-tests/review/<branch>/facts.md` if absent: it carries externally established facts (library and framework behaviour, with the source quoted) from pass to pass so finders and the session stop re-deriving them.
5. Select the angles from the roster in `.claude/review-policy.md` (trigger, tier, category are stated only there) and the model from the table below. Build the `args` object for the script.
6. Estimate the spend before launching: finders at opus ran 60k to 120k tokens each over a 600-line diff, so a pass costs about 0.1M per finder. A full 10-angle pass sits at the 1.0M notice line of the delegation surge breaker (memory `delegation-surge-breaker`); say so when it does.

Tell the user in one line what is being reviewed, at what level, full or incremental, and how many finders the workflow will spawn.

### Angles, caps, models

One model per level for every finder; the roster's tier column no longer selects a model and stays only to say which angles carry the repo-specific knowledge.

| Level | Model | Angles | Cap per angle | Gap sweep |
|---|---|---|---|---|
| `low` | sonnet | every roster angle whose "Runs when" matches the changed-file list and the diff | 4 | none |
| `standard` | opus | same | 4 when the numstat total (added plus deleted) is under 1000 lines, else 6 | none |
| `high` | fable | every roster angle, triggers ignored | 8 | yes |

Why this shape: cost scales with angles times diff size, and one model per level keeps the bill predictable from the finder count alone. The script spawns at most one agent per angle plus the fix-confirmation finder and, at `high`, the sweep; it refuses more than 14 angles.

Fable gate, `high` only. Before the workflow, tell the user in one short message: the diff size, the number of finders, and that the sweep is one more Fable agent. Then stop and wait. Run nothing on Fable until the user says go in this session; a `high` argument typed earlier is the request, not the permission. If the answer is no, or the session is non-interactive, run `standard` and say so in the final report.

## Phases 1 to 2: the workflow

Call `Workflow` once with the script below and these `args`:

```
{ worktree, base, head, branch, level, scratch, factsPath, policyPath,
  diffCmd,                       // the exact diff command for this pass (full or file-restricted)
  cap,                           // from the table
  angles: [{ name, model, categories: [...] }],   // from the roster; model is the level's model
  priorFindings: [...],          // state.json findings in an incremental pass, else []
  fixConfirmModel,               // the level's model
  sweepModel: model | null,      // high only
  rules: "<the hard rules for every agent, one paragraph: write only under the scratch directory; never modify the worktree or any other checkout; no network beyond curl -s to raw GitHub for an upstream source; never a cloud or identity call; never read a secret-shaped file or print a secret value>" }
```

The script returns `{ candidates, counts }`: every candidate every finder raised, each tagged with the angle that raised it, in finder order, with no merging and no judging; `counts` has finders and raw. The full result also lands in the task output file the completion notification names.

## Phase 3: triage, in the session

Read the result through a compact projection, not in full: a `python3` one-liner over the output file that prints one line per candidate, `file:line | category | angle | summary`. Open a candidate's `failure_scenario` and `evidence` only when the summary does not settle it. This is what keeps the session's context small; the file on disk saves nothing by itself.

Then, for the whole list:

1. **Merge by meaning.** Candidates that describe the same defect are one finding with the union of their angles, whatever lines they anchor to. Candidates on the same line that describe different defects stay separate. Location is never the key.
2. **Judge each finding** by the policy's Triage section: CONFIRMED by quoting the line or running the one command that settles it (a `git show`, a `grep`, a `task --dry`, a scratch `go test` in the scratch directory); PLAUSIBLE when the mechanism is real and the trigger is not pinned down, naming the observation that would settle it; REFUTED only with constructible proof, and the reason is written down. Reading is not verification of a semantic claim about a framework or an external system: run it or quote its source. Set `pre_existing` when `git show <base>:<file>` has the same defect.
3. **Cleanup categories** (`conventions`, `reuse`, `simplification`, `efficiency`, `altitude`) are reported as nits without judging; they change no code path.
4. A finding that will be fixed in this session gets its red test before the fix; that test is the proof, and the finding's `outcome` is reported afterwards.

## Phase 4: report

1. Severity: `nit` for every cleanup category; `pre_existing` when the base has the defect too; `important` otherwise.
2. Call `ReportFindings` once with `level` and the findings, CONFIRMED and PLAUSIBLE first, then the cleanup nits (no `verdict` on those), ranked per the policy. REFUTED candidates are not in the call.
3. Restate each finding in the reply on one line, `path:line, summary [angles]`, then each refutation on one line with its reason, name the level and whether the pass was full or incremental, and close with the counts line the policy defines: finders run, raw candidates, after merge, confirmed, plausible, refuted, cleanup nits. No praise, no overview of the PR, no clean list. An empty review is an empty findings call plus the counts line.
4. Append every externally established fact to `facts.md` (skip sentences already there) and write `state.json` with the head, the merge-base, and the kept findings, so the fix-confirmation finder of the next pass re-judges them. Both live under `manual-tests/review/<branch>/`, which is gitignored.
5. Append the pass to the delegation ledger (`~/.claude/delegation-ledger/ledger.tsv`, memory `delegation-ledger`): the `subagent_tokens`, `agent_count` and `duration_ms` from the completion notification, what the pass was, what it kept, and a verdict on the spend. Over 1.0M, say so in the reply.

If the user asks to act on a finding, that is new work under the normal rules (test first, then fix), not part of this skill. When findings are fixed later in the session, call `ReportFindings` again with each finding's `outcome` set.

## The script

```js
export const meta = {
  name: 'review',
  description: 'One finder per review angle, raw candidates back for the session to triage',
  phases: [{ title: 'Find' }, { title: 'Sweep' }],
}
const A = args
if (A.angles.length > 14) throw new Error(`refusing to spawn ${A.angles.length} finders; the roster has fewer angles than that`)
const CANDIDATE = { type: 'object', properties: {
  file: { type: 'string' }, line: { type: 'integer' }, category: { type: 'string' },
  summary: { type: 'string' }, failure_scenario: { type: 'string' }, evidence: { type: 'string' } },
  required: ['file', 'line', 'category', 'summary', 'failure_scenario'] }
const CANDIDATES = { type: 'object', properties: { candidates: { type: 'array', items: CANDIDATE } }, required: ['candidates'] }

const common = `Target: worktree ${A.worktree}, branch ${A.branch}, head ${A.head}, base ${A.base}. Diff: \`${A.diffCmd}\`. Commits: \`git -C ${A.worktree} log --oneline ${A.base}..${A.head}\`. Policy: ${A.policyPath}. Scratch directory, the only place you may write: ${A.scratch}. Facts established in earlier passes: ${A.factsPath}; read it first and do not re-derive what it states. ${A.rules}`
const opts = (label, phase, model) => {
  const o = { label, phase, schema: CANDIDATES, agentType: 'reviewer' }
  if (model) o.model = model
  return o
}
const brief = `Each candidate: file, line, category, one sentence naming the defect (summary), the failure scenario in at most 60 words (inputs and state, then the wrong outcome; for cleanup angles, the concrete cost), and evidence in one line (the quoted line, proto, mapper, upstream file or command you checked it against). The session judges every candidate itself, so half-believed candidates go through; uncertainty is not a reason to leave one out.`

phase('Find')
const finders = A.angles.map(a => () => agent(
  `${common}\nYou are a FINDER for angle "${a.name}" exactly as .claude/review-policy.md defines it. Read every changed file in the range in full, not only the hunks. Return at most ${A.cap} candidates; category is one of: ${a.categories.join(', ')}. ${brief}`,
  opts(`find:${a.name}`, 'Find', a.model)))
const names = A.angles.map(a => a.name)
if (A.priorFindings.length) {
  names.push('fix-confirmation')
  finders.push(() => agent(
    `${common}\nYou are the FIX-CONFIRMATION finder. For each prior finding below, decide on head ${A.head} whether it is resolved, moot because the code is gone, or still present. Return as candidates only the ones still present or only partly fixed, with file and line corrected to the current head and the category kept; say in the scenario what still fails. ${brief}\nPrior findings: ${JSON.stringify(A.priorFindings)}`,
    opts('find:fix-confirmation', 'Find', A.fixConfirmModel)))
}
let candidates = (await parallel(finders)).flatMap((r, i) => r ? r.candidates.map(c => ({ ...c, angle: names[i] })) : [])
log(`finders ${finders.length}, raw candidates ${candidates.length}`)

if (A.sweepModel) {
  phase('Sweep')
  const seen = candidates.map(c => ({ file: c.file, line: c.line, summary: c.summary }))
  const sweep = await agent(
    `${common}\nYou are the GAP-SWEEP finder. The candidates so far are attached; look only for what is not on the list: extracted or moved code that lost a guard, setup and teardown asymmetry in tests, a default flipped in config or in a fake, a docs promise with no code path, a control-plane change since the branch was cut. At most 8 candidates. ${brief}\nAlready raised: ${JSON.stringify(seen)}`,
    opts('find:sweep', 'Sweep', A.sweepModel))
  if (sweep) candidates = [...candidates, ...sweep.candidates.map(c => ({ ...c, angle: 'sweep' }))]
}

const counts = { finders: finders.length + (A.sweepModel ? 1 : 0), raw: candidates.length }
log(`raw candidates ${counts.raw} from ${counts.finders} finders`)
return { candidates, counts }
```
