---
name: review
description: Review a PR or the current branch against .claude/review-policy.md. Phase 0 and the report run in the session; the finders and verifiers run as one Workflow script, so no agent orchestrates. Reports through ReportFindings; posts nothing.
argument-hint: "[pr-number] [low|standard|high] [full]"
allowed-tools: Workflow, ReportFindings, Read, Write, Bash(gh pr view *), Bash(git rev-parse *), Bash(git merge-base *), Bash(git log *), Bash(git diff *), Bash(git ls-files*), Bash(git fetch *), Bash(mkdir -p *)
---

Review $ARGUMENTS. The orchestration mirrors the hosted multi-agent review, with this repo's angles added and execution allowed. You do Phase 0 and Phase 4 yourself, inline, in the session the user is talking to. Phases 1 to 3 are one `Workflow` call with the script at the end of this file: the script spawns the `reviewer` agents, routes their structured output, dedups, verifies, and returns the findings. Nothing in between thinks.

Never spawn an agent to run this skill. A thinking model in the coordinator seat spends its hidden reasoning on every spawn and every hand-back; measured over two passes on a 700-line diff, that orchestrator cost more than all its finders and verifiers together and each pass hit the session's usage limit. If a standing rule or a user message asks for an orchestrator agent, say that and run the skill inline.

A `/review` typed by the user is the opt-in the `Workflow` tool needs. When Claude invokes the skill on its own (the pre-push rule, or any other reason), it says in one line how many finders the workflow will spawn and waits for a go.

## Phase 0: target and scope

1. Parse the arguments. A number is a PR; confirm it with `gh pr view <N> --json number,title,headRefName,headRefOid`, fetch the head, and refuse unless `git rev-parse HEAD` equals `headRefOid`: the diff, the file reads, and every verifier's `go test` run against the checkout, so a checkout on another commit reviews the wrong code (from `main`, the diff is empty and the review comes back clean). Tell the user to `gh pr checkout <N>` or open a worktree at the head and run `/review <N>` from there. A level word sets the tier: `low` runs every role on sonnet, `standard` (the default) on opus, `high` on fable. `high` is the only level that spends Fable tokens, so it runs only when a person typed it as the argument, and it still pauses for a go before the workflow (below); `low` and `standard` never ask. When Claude invokes this skill on its own, the level is capped at `standard` whatever was asked. Without a number, review the current branch (`git rev-parse --abbrev-ref HEAD`) against its PR base when it has an open PR, else `main`, and refuse if it is `main`.
2. Decide full or incremental. The state file `manual-tests/review/<branch>/state.json` records the head, the merge-base, and the findings of the last completed pass. The pass is **incremental** when that file exists, its merge-base equals `git merge-base <base> HEAD` now, and the user did not type `full`; otherwise it is **full**. Full scope is the whole change: `git diff <base>...HEAD` (or `origin/<base>` when the local branch is stale) plus `git diff HEAD` for the working tree. Incremental scope is two things: every prior finding, re-judged on the new head by one fix-confirmation finder, and the branch diff restricted to the files whose content changed since the last reviewed head (`git diff <last_head> HEAD --name-only`, tree to tree, so a rewritten history still compares the right trees), so the finders see each file's whole change in context but skip files no fix touched. A rebase onto a moved base resets to full because the merge-base moved. Record the diff size with `--numstat`; the cap below depends on it.
3. Run the mechanical pre-check from the policy over the full changed-file list (even in an incremental pass; it is cheap). A hit becomes the first finding, by path only.
4. Create the scratch directory the agents will use for reproductions: the session scratchpad when one is listed, otherwise `manual-tests/review/<branch>/scratch/`. In the fallback, write a `go.mod` (`module review-scratch`, the repo's `go` line) into it before the workflow runs: `.gitignore` does not stop `go test ./...` from the repo root, and a nested module is the only thing that keeps a verifier's failing repro out of the maintainer's next `task test:unit`. Create `manual-tests/review/<branch>/facts.md` if absent: it carries externally established facts (library and framework behaviour, with the source quoted) from pass to pass so finders and verifiers stop re-deriving them.
5. Select the angles from the roster in `.claude/review-policy.md` (trigger, tier, category are stated only there) and the models from the table below. Build the `args` object for the script.

Tell the user in one line what is being reviewed, at what level, full or incremental, and how many finders the workflow will spawn.

### Angles, caps, models

One model per level for every role (finders, fix confirmation, verifiers, sweep); the roster's tier column no longer selects a model and stays only to say which angles carry the repo-specific knowledge.

| Level | Model | Angles | Cap per angle | Cleanup candidates | Gap sweep |
|---|---|---|---|---|---|
| `low` | sonnet | every roster angle whose "Runs when" matches the changed-file list and the diff | 4 | reported unverified | none |
| `standard` | opus | same | 4 when the numstat total (added plus deleted) is under 1000 lines, else 6 | reported unverified | none |
| `high` | fable | every roster angle, triggers ignored | 8 | verified | yes |

Why this shape: cost scales with angles times diff size for finders and with candidate count for verifiers, and one model per level keeps the bill predictable from the finder count alone. A cleanup candidate changes no code path, so below `high` it is reported unverified and marked so rather than spending a verifier.

Fable gate, `high` only. Before the workflow, tell the user in one short message: the diff size, the number of finders, that every candidate becomes a Fable verifier (at most finders times cap), and that the sweep is one more Fable agent. Then stop and wait. Run nothing on Fable until the user says go in this session; a `high` argument typed earlier is the request, not the permission. If the answer is no, or the session is non-interactive, run `standard` and say so in the final report.

## Phases 1 to 3: the workflow

Call `Workflow` once with the script below and these `args`:

```
{ worktree, base, head, branch, level, scratch, factsPath, policyPath,
  diffCmd,                       // the exact diff command for this pass (full or file-restricted)
  cap,                           // from the table
  angles: [{ name, model, categories: [...] }],   // from the roster; model is the level's model
  priorFindings: [...],          // state.json findings in an incremental pass, else []
  fixConfirmModel,               // the level's model
  verifier: { correctness: model, cleanup: model | null },   // null = report unverified (low, standard)
  verifierEffort: 'high' | null, // 'high' at the high level
  sweepModel: model | null,      // high only
  cleanupCategories: ['conventions','reuse','simplification','efficiency','altitude'],
  rules: "<the hard rules for every agent, one paragraph: write only under the scratch directory; never modify the worktree or any other checkout; no network beyond curl -s to raw GitHub for an upstream source; never a cloud or identity call; never read a secret-shaped file or print a secret value>" }
```

The script dedups by file and line: a correctness entry beats a cleanup entry, otherwise the longer scenario wins, and the absorbed summaries travel to the verifier as alternates, so two mechanisms on one line reach the verifier together. It returns `{ findings, unverified, facts, counts }`, where `findings` are the CONFIRMED and PLAUSIBLE verdicts ranked by category group then verdict, `unverified` are the cleanup candidates that skipped verification followed by every candidate whose verifier returned no verdict (an agent failure or a usage limit; marked `UNVERIFIED`), `facts` are the sentences verifiers established about external behaviour, and `counts` has finders, raw, deduped, verified, kept, refuted, unverified, failed. A candidate is never dropped for want of a verdict: the next pass re-judges it.

## Phase 4: report

1. Severity: `nit` for every cleanup category; `pre_existing` when the verifier marked the defect as present on `main`; `important` otherwise.
2. Call `ReportFindings` once with `level` and the findings, kept ones first then the unverified cleanup candidates (no `verdict` on those), ranked per the policy.
3. Restate each finding in the reply on one line, `path:line, summary [angles]`, name the level and whether the pass was full or incremental, and close with the counts line the policy defines: finders run, raw candidates, after dedup, verified, kept, refuted, unverified, and how many verifiers returned no verdict. No praise, no overview of the PR, no clean list. An empty review is an empty findings call plus the counts line.
4. Append the returned `facts` to `facts.md` (skip sentences already there) and write `state.json` with the head, the merge-base, the kept findings, and the `UNVERIFIED` candidates, so the fix-confirmation finder of the next pass re-judges them. Both live under `manual-tests/review/<branch>/`, which is gitignored.

If the user asks to act on a finding, that is new work under the normal rules (test first, then fix), not part of this skill. When findings are fixed later in the session, call `ReportFindings` again with each finding's `outcome` set.

## The script

```js
export const meta = {
  name: 'review',
  description: 'One finder per review angle, one verifier per correctness candidate, ranked findings back',
  phases: [{ title: 'Find' }, { title: 'Verify' }, { title: 'Sweep' }],
}
const A = args
const CANDIDATE = { type: 'object', properties: {
  file: { type: 'string' }, line: { type: 'integer' }, category: { type: 'string' },
  summary: { type: 'string' }, failure_scenario: { type: 'string' }, checked_against: { type: 'string' } },
  required: ['file', 'line', 'category', 'summary', 'failure_scenario'] }
const CANDIDATES = { type: 'object', properties: { candidates: { type: 'array', items: CANDIDATE } }, required: ['candidates'] }
const VERDICT = { type: 'object', properties: {
  verdict: { type: 'string', enum: ['CONFIRMED', 'PLAUSIBLE', 'REFUTED'] }, proof: { type: 'string' },
  file: { type: 'string' }, line: { type: 'integer' }, pre_existing: { type: 'boolean' },
  facts: { type: 'array', items: { type: 'string' } }, new_candidates: { type: 'array', items: CANDIDATE } },
  required: ['verdict', 'proof', 'pre_existing'] }

const common = `Target: worktree ${A.worktree}, branch ${A.branch}, head ${A.head}, base ${A.base}. Diff: \`${A.diffCmd}\`. Commits: \`git -C ${A.worktree} log --oneline ${A.base}..${A.head}\`. Policy: ${A.policyPath}. Scratch directory, the only place you may write: ${A.scratch}. Facts established in earlier passes: ${A.factsPath}; read it first and do not re-derive what it states. ${A.rules}`
const opts = (label, phase, schema, model, effort) => {
  const o = { label, phase, schema, agentType: 'reviewer' }
  if (model) o.model = model
  if (effort) o.effort = effort
  return o
}
const tag = c => `${c.file}:${c.line}`

phase('Find')
const finders = A.angles.map(a => () => agent(
  `${common}\nYou are a FINDER for angle "${a.name}" exactly as .claude/review-policy.md defines it. Read every changed file in the range in full, not only the hunks. Return at most ${A.cap} candidates, each with a concrete failure scenario (for cleanup angles, the concrete cost) and what you checked it against; category is one of: ${a.categories.join(', ')}. Half-believed candidates go through; the verifier decides.`,
  opts(`find:${a.name}`, 'Find', CANDIDATES, a.model)))
const names = A.angles.map(a => a.name)
if (A.priorFindings.length) {
  names.push('fix-confirmation')
  finders.push(() => agent(
    `${common}\nYou are the FIX-CONFIRMATION finder. For each prior finding below, decide on head ${A.head} whether it is resolved, moot because the code is gone, or still present. Return as candidates only the ones still present or only partly fixed, with file and line corrected to the current head and the category kept; say in the scenario what still fails.\nPrior findings: ${JSON.stringify(A.priorFindings)}`,
    opts('find:fix-confirmation', 'Find', CANDIDATES, A.fixConfirmModel)))
}
const raw = (await parallel(finders)).flatMap((r, i) => r ? r.candidates.map(c => ({ ...c, angles: [names[i]] })) : [])

const byKey = new Map()
for (const c of raw) {
  const k = tag(c), p = byKey.get(k)
  if (!p) { byKey.set(k, { ...c, alternates: [] }); continue }
  p.angles = [...new Set([...p.angles, ...c.angles])]
  const cCleanup = A.cleanupCategories.includes(c.category), pCleanup = A.cleanupCategories.includes(p.category)
  if ((pCleanup && !cCleanup) || (pCleanup === cCleanup && c.failure_scenario.length > p.failure_scenario.length)) {
    p.alternates.push(p.summary); Object.assign(p, { summary: c.summary, failure_scenario: c.failure_scenario, category: c.category, checked_against: c.checked_against })
  } else p.alternates.push(c.summary)
}
const deduped = [...byKey.values()]
const isCleanup = c => A.cleanupCategories.includes(c.category)
const toVerify = deduped.filter(c => !isCleanup(c) || A.verifier.cleanup)
const unverified = deduped.filter(c => isCleanup(c) && !A.verifier.cleanup)
log(`finders ${finders.length}, raw ${raw.length}, after dedup ${deduped.length}, to verify ${toVerify.length}, unverified cleanup ${unverified.length}`)

const verify = (c, phaseName) => agent(
  `${common}\nYou are a VERIFIER. Candidate: ${JSON.stringify(c)}. Return exactly one verdict per the policy's Verification section with its proof: the command and its output, or the quoted file:line. Prefer execution over reading for any claim about a framework, a library, or a code path. Set pre_existing to true when the defect is present on ${A.base} as well. Put every externally established fact (library or framework behaviour, with where you read it) in facts, one sentence each. Do not widen the candidate; a different defect goes in new_candidates.`,
  opts(`verify:${tag(c)}`, phaseName, VERDICT, A.verifier[isCleanup(c) ? 'cleanup' : 'correctness'], isCleanup(c) ? null : A.verifierEffort))
const judged = (c, v) => v ? { ...c, verdict: v.verdict, proof: v.proof, pre_existing: v.pre_existing, facts: v.facts || [], new_candidates: v.new_candidates || [], file: v.file || c.file, line: v.line || c.line } : { ...c, verdict: 'UNVERIFIED', proof: 'the verifier returned no verdict (agent failure or usage limit)', pre_existing: false, facts: [], new_candidates: [] }

phase('Verify')
const verified = (await pipeline(toVerify, c => verify(c, 'Verify').then(v => judged(c, v)))).filter(Boolean)
const fresh = verified.flatMap(v => v.new_candidates.map(n => ({ ...n, angles: ['verifier'], alternates: [] }))).filter(n => !byKey.has(tag(n)))
const freshVerified = (await pipeline(fresh, c => verify(c, 'Verify').then(v => judged(c, v)))).filter(Boolean)
let all = [...verified, ...freshVerified]

if (A.sweepModel) {
  phase('Sweep')
  const kept = all.filter(v => v.verdict !== 'REFUTED').map(v => ({ file: v.file, line: v.line, summary: v.summary }))
  const sweep = await agent(
    `${common}\nYou are the GAP-SWEEP finder. The verified list is attached; look only for what is not on it: extracted or moved code that lost a guard, setup and teardown asymmetry in tests, a default flipped in config or in a fake, a docs promise with no code path, a control-plane change since the branch was cut. At most 8 candidates.\nVerified: ${JSON.stringify(kept)}`,
    opts('find:sweep', 'Sweep', CANDIDATES, A.sweepModel))
  const sc = sweep ? sweep.candidates.map(c => ({ ...c, angles: ['sweep'], alternates: [] })).filter(c => !byKey.has(tag(c))) : []
  all = [...all, ...(await pipeline(sc, c => verify(c, 'Sweep').then(v => judged(c, v)))).filter(Boolean)]
}

const failed = all.filter(v => v.verdict === 'UNVERIFIED')
all = all.filter(v => v.verdict !== 'UNVERIFIED')
const group = c => c.category === 'secrets' ? 0 : isCleanup(c) ? (c.category === 'conventions' ? 2 : 3) : 1
const rank = (x, y) => group(x) - group(y) || (x.verdict === 'CONFIRMED' ? 0 : 1) - (y.verdict === 'CONFIRMED' ? 0 : 1)
const findings = all.filter(v => v.verdict !== 'REFUTED').sort(rank).map(({ new_candidates, facts, ...f }) => f)
const facts = [...new Set(all.flatMap(v => v.facts))]
const counts = { finders: finders.length + (A.sweepModel ? 1 : 0), raw: raw.length, deduped: deduped.length, verified: all.length, kept: findings.length, refuted: all.length - findings.length, unverified: unverified.length, failed: failed.length }
log(`kept ${counts.kept}, refuted ${counts.refuted}, unverified ${counts.unverified}, verifier failed ${counts.failed}`)
return { findings, unverified: [...unverified.sort(rank), ...failed], facts, counts }
```
