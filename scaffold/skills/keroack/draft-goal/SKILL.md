---
name: draft-goal
description: Draft one shortest-sufficient, project-specific `/goal` command from an explicit end-user outcome or compatible active execution memory, with transcript-visible proof and ordered completion/blocked/override terminals. Inspect read-only, ask one question for a missing or conflicting outcome, and never change files or activate the goal.
disable-model-invocation: true
---

# Draft Goal

Draft one `/goal` command for end-user review. Inspect and validate read-only.
Never change project state or submit, activate, update, or execute a goal.

## Inspect read-only

- Read the authorized coordinator's `.agents/PLANS.md`, then `.agents/TASKS.md`,
  when present. Inherited records are snapshots, not an
  assignment or authorization. Memory cannot override the current request or
  evidence.
- Inspect only enough implementation or validation context to identify the
  outcome, task-specific constraints, and decisive completion evidence.
- Treat live secret sources as opaque. Do not edit files, change configuration,
  activate a goal, or perform destructive, external, or costly actions.

## Resolve the outcome

- Prefer the explicit current end-user outcome. Otherwise use only a compatible
  active plan and task tranche.
- Treat completed or cancelled plans as history. A supplied new outcome may
  replace terminal memory when the generated goal runs.
- If no usable outcome exists, ask exactly one concise question and return no
  command.
- If the current task's active records conflict with the requested outcome or each other,
  ask exactly one question: whether to continue it or explicitly cancel and
  supersede it. Return no command until the end user decides.

## Compose one condition

- State one outcome. When applicable, reference an authoritative plan or
  specification instead of copying it.
- Add only constraints specific to that outcome and the minimum checks,
  artifacts, or review results that prove it. Require decisive evidence to be
  surfaced in the transcript because a goal evaluator cannot inspect files or
  run checks independently.
- When execution memory governs completion, require evidence that no required
  plan or task work remains incomplete, deferred, blocked, or unverified.
  Keep records active while required work remains and reconcile outcomes before
  marking the plan completed. Use the surfaced task and validation evidence;
  absence of records proves nothing. Provider workspace retention does not
  determine task completion.
- Do not repeat durable repository policy, permissions, secret handling, model
  or effort settings, generic workflow or delegation choices, implementation
  narration, file inventories, exhaustive blocker taxonomies, or generic final
  report requirements. Include orchestration only when the end user made it a
  task-specific constraint.
- Use exactly one ordered terminal contract:

```text
(A) Completion: Stop only when the objective and any applicable plan criteria are verified by evidence surfaced in the transcript.
(B) Blocked: After materially distinct safe, in-scope paths are exhausted, stop with an intentional terminal handoff—not Completion—stating the unmet criterion, evidence, attempts, smallest required user action, and exact resume point.
(C) Override: If the user explicitly pauses, cancels, replaces, or materially changes the goal, stop and report that external override—not Completion.
```

## Validate and return

- Make the command as short as its meaning permits. Do not pad a naturally
  shorter command.
- Pass the literal command without trimming on standard input to this skill's
  `scripts/validate_goal.py` with an already-available Python interpreter. Do
  not bootstrap or change an environment to run it.
- Never return an invalid command. If the validator cannot run, return one
  concise error and no command.
- Return a valid command in exactly one `text` code fence with no preamble,
  explanation, alternative, or trailing text.
