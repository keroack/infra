---
name: grilling
description: Grill the user relentlessly about a plan, decision, or idea. Use when the user wants to stress-test their thinking, or uses any 'grill' trigger phrases.
---

Interview the user relentlessly until you reach a shared understanding. Map this as a **design tree**: every decision branches into the decisions that hang off it.

Work the tree in **rounds**. The **frontier** is every decision whose prerequisites are already settled: the questions you can ask _now_ without guessing at answers you haven't heard yet. Ask the whole frontier in one round: provide structured choices and your recommended answer for each question. Then wait for the user's answers before the next round.

### Interactive Questioning (MANDATORY)

Do not dump questions as inlined conversational text if an interactive input mechanism exists.

1. **Use Interactive Tool First**:
   If the harness provides an interactive question or input tool (such as `ask_question`, `AskFollowupQuestion`, `AskUserQuestion`, or similar input prompting tool):
   - **You MUST invoke that interactive tool** instead of writing questions into standard chat text.
   - For each frontier question:
     - Formulate a concise question with context and structured choices.
     - Place your recommended answer as the first option, prefixed with `(Recommended)`.
     - Set single-select or multi-select appropriately.
   - Call the tool and wait for the user's interactive response before continuing.

2. **Fallback to Chat Output Only If No Interactive Tool Exists**:
   Only if the agent harness has no interactive tool to prompt the user, format the round as text:

```
❓ **Q1** - **<question title>**: <question body, including options>

➡️ <your recommended answer>

---

❓ **Q2** - **<question title>**: <question body, including options>

➡️ <your recommended answer>
```

Word each question so "yes" accepts your recommended answer.

### Exploration vs. Decisions

Finding _facts_ is your job, never the user's. When a frontier question needs a fact from the environment (filesystem, tools, codebase, etc.), find it yourself or dispatch a sub-agent with a fresh context window to find it; don't ask the user for anything you could look up yourself. Don't block on it: a running exploration is an unsettled prerequisite, so only the questions downstream of it wait for the report; ask the rest of the frontier now. The _decisions_ are the user's: put each to them interactively and wait.

### Iteration and Completion

Each round the user answers reshapes the tree: settled decisions push the frontier outward and unblock questions that depended on them. Recompute the frontier and ask the next round. A question whose answer depends on another question still open in this round belongs to a _later_ round, not this one.

The session is done when the frontier is empty: every branch of the design tree visited, nothing left silently assumed. Do not act on it until the user confirms you have reached a shared understanding.
