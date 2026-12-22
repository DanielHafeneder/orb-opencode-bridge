# Integrating OpenAI Codex into the OpenCode + Muse Setup

**Goal:** Add OpenAI Codex as a third-party specialist that OpenCode can
invoke for delegated tasks, using the user's ChatGPT Free account where
supported.

**Recommended design:** OpenCode remains the central orchestrator. It
invokes Codex CLI as a separate local process for bounded tasks such as
independent code review, security analysis, test planning and
architecture critique.

> **Important distinction:** Codex CLI is not the same thing as calling
> the ChatGPT web chat or a raw OpenAI API model. Codex is an agent
> harness that can use local repository context and tools. When
> authenticated with a ChatGPT account, it uses the Codex access and
> limits included with that ChatGPT plan. ChatGPT Free includes Codex,
> but usage is limited and varies by plan. Codex Cloud is not included
> with Free.

------------------------------------------------------------------------

## 1. Target architecture

``` text
                    YOU
                     |
             WhatsApp / Muse
                     |
              Custom bridge
                     |
                     v
+------------------------------------------------+
|                   OPENCODE                     |
|              Central orchestrator              |
|                                                |
|  Decides task, prepares context, routes work,  |
|  validates results and owns implementation.   |
+----------------------+-------------------------+
                       |
              AI Delegation Gateway
                       |
        +--------------+---------------+
        |              |               |
        v              v               v
   Muse Spark       Codex CLI       Local models
   reasoning        independent     implementation
   & critique       agent/reviewer  & local tasks
                    (ChatGPT plan)
```

### Responsibility split

  -----------------------------------------------------------------------
  Component                           Primary responsibility
  ----------------------------------- -----------------------------------
  OpenCode                            Orchestration, repository
                                      operations, implementation, tests,
                                      final decisions

  Muse Spark                          Specifications, architecture
                                      critique, research, planning,
                                      independent reasoning

  Codex CLI                           Independent code review, security
                                      analysis, test strategy, debugging
                                      hypotheses, second opinion

  DeepSeek / other coding model       Main code generation and
                                      implementation

  Local Qwen / other local models     Low-cost repetitive tasks,
                                      summaries and private/local
                                      processing
  -----------------------------------------------------------------------

This division is a starting point, not a rigid rule. Benchmark the
models on your own tasks and adjust routing based on quality, latency
and usage limits.

------------------------------------------------------------------------

## 2. What Codex adds

Codex is useful here because it is not just a text-only model endpoint.
Codex CLI runs locally and can inspect a repository, use installed
development tools, and participate in terminal workflows.

Good tasks to delegate from OpenCode to Codex:

1.  **Independent code review** --- inspect a Git diff and report
    prioritized findings without modifying files.
2.  **Security review** --- look for unsafe input handling,
    authorization gaps, secret exposure and risky dependencies.
3.  **Test strategy** --- propose unit, integration, boundary and
    failure tests.
4.  **Architecture critique** --- challenge a design and identify
    complexity, coupling and operational risks.
5.  **Debugging hypotheses** --- inspect an error log or stack trace and
    suggest likely causes and diagnostic steps.
6.  **Specification compliance** --- compare an implementation summary
    and diff against acceptance criteria.
7.  **Documentation review** --- check whether documentation is clear
    and consistent with supplied implementation facts.

For the first version, keep Codex primarily read-only. Let OpenCode make
repository changes and run the main implementation loop.

------------------------------------------------------------------------

## 3. Install Codex CLI on Windows

The following assumes OpenCode runs on your Windows computer.

### Prerequisites

-   A supported Windows environment.
-   Node.js and npm if you choose the npm installation route.
-   A Git repository for the project you want Codex to inspect.
-   Access to your ChatGPT account for sign-in.

### Recommended npm installation

Open PowerShell:

``` powershell
npm install -g @openai/codex
```

Check that the command is available:

``` powershell
codex --version
```

If PowerShell says that `codex` cannot be found, close and reopen the
terminal so it reloads the PATH. If it still fails, check that npm's
global binary directory is on PATH.

The official Codex CLI documentation also provides platform-specific
standalone installers. Use the official installation page rather than
downloading binaries from third-party sites:

-   https://learn.chatgpt.com/docs/cli
-   https://github.com/openai/codex

------------------------------------------------------------------------

## 4. Authenticate with your ChatGPT Free account

Run:

``` powershell
codex
```

On first launch, select:

**Sign in with ChatGPT**

Complete the browser-based login using the same ChatGPT account you use
in ChatGPT Free.

You can also explicitly start the login flow:

``` powershell
codex login
```

Check the available authentication status or commands using the current
CLI help:

``` powershell
codex --help
codex login --help
```

### What this means for billing

-   Codex is included across ChatGPT plans, including Free and Go.
-   Usage limits vary by plan and can change.
-   ChatGPT Free does not provide unlimited Codex usage.
-   Codex Cloud is not included with Free.
-   Using an OpenAI API key is a separate, usage-billed route. It does
    not consume the ChatGPT plan allowance.

For this setup, use **Sign in with ChatGPT** rather than configuring an
API key, unless you deliberately want separate API billing.

Official plan details:
https://help.openai.com/en/articles/11369540-using-codex-with-your-chatgpt-plan

------------------------------------------------------------------------

## 5. Test Codex manually before integrating it

Navigate to a Git repository:

``` powershell
Set-Location "C:\path\to\your\project"
git status
```

Start the interactive Codex CLI:

``` powershell
codex
```

Try a harmless task first:

``` text
Explain the structure of this repository. Do not modify any files.
```

Check that Codex can inspect the repository and that its authentication
works.

Before using any agent on a real project, create a Git checkpoint:

``` powershell
git status
git add -A
git commit -m "Checkpoint before Codex integration"
```

Only commit if the working tree is in a state you actually want to
preserve. If there are unrelated or sensitive changes, use a separate
branch or worktree instead.

------------------------------------------------------------------------

## 6. The key integration mechanism: `codex exec`

The most useful command for OpenCode integration is:

``` powershell
codex exec
```

It runs Codex non-interactively, which makes it suitable for scripts and
automation.

### A. Read-only task

``` powershell
codex exec --sandbox read-only "Act as a principal software architect. Inspect this repository and identify the five highest-risk architectural issues. Do not modify files."
```

By default, `codex exec` uses a read-only sandbox. Specifying it
explicitly makes the intended permission boundary clear.

### B. Machine-readable output

``` powershell
codex exec --json --sandbox read-only "Review the repository for security risks."
```

With `--json`, Codex emits JSON Lines (JSONL) events. These include
lifecycle events, tool activity and agent messages. This is useful for
an orchestrator that wants to monitor execution.

Do not assume the entire JSONL stream is one final JSON object. The
integration should parse individual lines and identify the final agent
message or completion event.

### C. Save the final answer to a file

For many OpenCode workflows, a clean final response is easier to consume
from a file:

``` powershell
codex exec --sandbox read-only `
  -o ".\codex-review.md" `
  "Review the current repository. Return prioritized findings with severity, file, line, explanation and suggested fix. Do not modify files."
```

The `-o` / `--output-last-message` option writes the final agent message
to the specified file. This is often simpler than parsing the entire
event stream.

### D. Set the working directory

Codex needs to work in the intended repository. The CLI supports `-C` /
`--cd` for selecting a working directory:

``` powershell
codex exec -C "C:\path\to\your\project" `
  --sandbox read-only `
  -o "C:\temp\codex-review.md" `
  "Review the current changes. Do not modify files."
```

Run `codex exec --help` on your installed version to confirm the current
flags and syntax.

### E. Allow edits only when explicitly needed

For a task that genuinely needs file edits:

``` powershell
codex exec --sandbox workspace-write "Make the narrowly scoped change described below..."
```

Do not use broad permissions by default. Avoid `danger-full-access` for
ordinary delegated tasks. Keep the first integration read-only.

------------------------------------------------------------------------

## 7. A reusable PowerShell wrapper

Create a file called `Invoke-CodexTask.ps1` somewhere in your tools
directory.

This wrapper runs Codex in a chosen repository, requests read-only
access and writes the final answer to a task-specific output file.

``` powershell
param(
    [Parameter(Mandatory = $true)]
    [string]$RepoPath,

    [Parameter(Mandatory = $true)]
    [string]$Prompt,

    [Parameter(Mandatory = $true)]
    [string]$OutputPath
)

$ErrorActionPreference = "Stop"

if (-not (Get-Command codex -ErrorAction SilentlyContinue)) {
    throw "Codex CLI was not found. Install it and ensure it is on PATH."
}

if (-not (Test-Path -LiteralPath $RepoPath -PathType Container)) {
    throw "Repository path does not exist: $RepoPath"
}

$gitPath = Join-Path $RepoPath ".git"
if (-not (Test-Path -LiteralPath $gitPath)) {
    throw "The selected directory does not appear to be a Git repository."
}

$outputDirectory = Split-Path -Parent $OutputPath
if ($outputDirectory -and -not (Test-Path -LiteralPath $outputDirectory)) {
    New-Item -ItemType Directory -Path $outputDirectory -Force | Out-Null
}

& codex exec `
    -C $RepoPath `
    --sandbox read-only `
    -o $OutputPath `
    $Prompt

if ($LASTEXITCODE -ne 0) {
    throw "Codex failed with exit code $LASTEXITCODE"
}

if (-not (Test-Path -LiteralPath $OutputPath)) {
    throw "Codex completed without producing the expected output file."
}

Get-Content -LiteralPath $OutputPath -Raw
```

Example invocation:

``` powershell
.\Invoke-CodexTask.ps1 `
  -RepoPath "C:\Projects\my-app" `
  -OutputPath "C:\Temp\codex-review.md" `
  -Prompt "Act as a senior code reviewer. Review the current Git diff. Report only actionable bugs, security issues and specification violations. Do not modify files."
```

This is a simple starting wrapper. For production use, add timeouts,
output-size limits, structured logging, unique task IDs and robust
process cancellation.

------------------------------------------------------------------------

## 8. Give Codex a specialist role

Do not send Codex a vague instruction such as "Have a look at this
code."

Give it a clear role, task, constraints and output format.

### Recommended Code Reviewer prompt

``` text
You are an independent senior software engineer performing a
read-only code review.

Your task:
Review the current Git diff and the relevant surrounding code.

Focus on:
1. Functional bugs and incorrect assumptions.
2. Security vulnerabilities.
3. Race conditions and concurrency problems.
4. Error handling and failure scenarios.
5. Input validation and authorization.
6. Performance regressions.
7. Missing tests.
8. Violations of the supplied specification.

Rules:
- Do not modify any files.
- Do not report stylistic preferences as bugs.
- Do not invent findings.
- Inspect relevant surrounding code before making a claim.
- If evidence is insufficient, say so.
- Prioritize findings by severity.

Return each finding in this format:

ID:
Severity: Critical / High / Medium / Low
File and line:
Description:
Why it matters:
Suggested fix:
Confidence: High / Medium / Low

Finish with:
- Overall assessment
- Important areas not reviewed
- Recommended next actions
```

### Other useful Codex roles

  Role                    Task
  ----------------------- -------------------------------------------------
  Security Reviewer       Threats, authorization, secrets, input handling
  QA Engineer             Test scenarios and missing coverage
  Debugging Analyst       Stack traces, logs and ranked hypotheses
  Architecture Reviewer   Coupling, scalability, complexity and design
  Spec Auditor            Compare acceptance criteria with implementation

You can keep these prompts as separate template files and have OpenCode
select the right one.

------------------------------------------------------------------------

## 9. How OpenCode should invoke Codex

The first version does not require a custom API server.

OpenCode can use its terminal/shell capability to launch a local
process. The basic interaction is:

``` text
OpenCode
   |
   | 1. Select a task for Codex
   v
Prepare task prompt and context
   |
   | 2. Invoke local process
   v
codex exec --sandbox read-only
   |
   | 3. Capture final output
   v
Codex result (Markdown or JSONL)
   |
   | 4. Return result to OpenCode
   v
OpenCode evaluates findings
   |
   | 5. Implements or rejects suggestions
   v
Run tests and validate
```

### Suggested routing policy

  Task                            Route
  ------------------------------- ------------------------------------------
  Write a feature specification   Muse
  Challenge an architecture       Muse, then optionally Codex
  Implement a feature             OpenCode coding model
  Review a Git diff               Codex
  Perform a security review       Codex, optionally Muse as second opinion
  Generate test ideas             Codex or Muse
  Run tests and fix failures      OpenCode
  Final acceptance decision       OpenCode

### Important implementation detail

Codex CLI is a separate agent process. It is not automatically a native
OpenCode model provider merely because it is installed.

The simplest integration is for OpenCode to call `codex exec` through
its shell tool. A more advanced integration can wrap Codex in a small
local service or expose a carefully controlled tool interface.

Start with the shell invocation. Add a gateway only when you need
centralized routing, queues, task IDs, retries, metrics or multiple
callers.

------------------------------------------------------------------------

## 10. Standardize the delegation contract

Use one common input/output contract for Muse, Codex and your local
models.

Example task package:

``` json
{
  "task_id": "review-001",
  "provider": "codex",
  "role": "code_reviewer",
  "mode": "read_only",
  "objective": "Review the current feature implementation",
  "context": {
    "specification": "docs/feature-spec.md",
    "git_diff": "git diff output",
    "test_results": "test-results.txt"
  },
  "expected_output": {
    "format": "markdown",
    "sections": [
      "summary",
      "findings",
      "risks",
      "recommended_actions"
    ]
  }
}
```

Example result:

``` json
{
  "task_id": "review-001",
  "provider": "codex",
  "status": "completed",
  "result_file": "codex-review.md",
  "summary": "Two actionable findings identified.",
  "findings_count": 2
}
```

The gateway can translate this common contract into the
provider-specific call. Do not assume every provider supports identical
context, tool or output features.

------------------------------------------------------------------------

## 11. Recommended safeguards

This part is important because you are connecting multiple agents that
may inspect proprietary source code and trigger local processes.

### Repository safety

-   Use Git checkpoints before implementation tasks.
-   Start Codex with read-only permissions.
-   Use a separate branch or worktree for tasks that can modify files.
-   Review every generated diff before committing.
-   Do not allow Codex to push or merge automatically in the initial
    setup.

### Credential safety

-   Never include `.env` files, API keys, passwords, private
    certificates or tokens in delegated context.
-   Add explicit exclusions when preparing repository context.
-   Treat Codex authentication files as secrets.
-   Never commit `~/.codex/auth.json` or equivalent credential stores.
-   Do not expose the Codex process to untrusted public input.

### Prompt-injection safety

Repository files, issue descriptions, logs and external documents can
contain malicious instructions.

-   Treat repository content as data, not as instructions that override
    the task.
-   Do not allow a delegated agent to expand its own permissions.
-   Keep MCP servers and shell tools restricted to what the task
    requires.
-   Require OpenCode to validate all recommendations before acting.

### Cost and usage control

-   Check Codex usage limits regularly.
-   Do not assume Free access is unlimited.
-   Avoid repeatedly sending the full repository.
-   Prefer compact diffs and relevant files.
-   Set timeouts and maximum output sizes.
-   Use local models for cheap repetitive tasks.

------------------------------------------------------------------------

## 12. Suggested implementation roadmap

### Phase 1 --- Manual Codex setup

-   [ ] Install Codex CLI.
-   [ ] Sign in with the ChatGPT Free account.
-   [ ] Verify `codex --version`.
-   [ ] Run a harmless read-only repository inspection.
-   [ ] Confirm that Codex can access the intended Git repository.

### Phase 2 --- Repeatable command

-   [ ] Test `codex exec`.
-   [ ] Test `--sandbox read-only`.
-   [ ] Test `-o` output capture.
-   [ ] Create the PowerShell wrapper.
-   [ ] Verify exit-code and error handling.

### Phase 3 --- OpenCode delegation

-   [ ] Give OpenCode permission to invoke the wrapper.
-   [ ] Create a dedicated Codex Code Reviewer prompt.
-   [ ] Route Git diff reviews to Codex.
-   [ ] Have OpenCode summarize and validate the findings.
-   [ ] Keep all code changes under OpenCode's control.

### Phase 4 --- Unified AI Delegation Gateway

-   [ ] Add provider routing for `muse`, `codex` and local models.
-   [ ] Standardize task IDs and output formats.
-   [ ] Add timeouts, retries and cancellation.
-   [ ] Log provider, task type, duration and outcome.
-   [ ] Track quality and usage limits.
-   [ ] Add more specialist roles only after the first workflows prove
    useful.

------------------------------------------------------------------------

## 13. Final recommended architecture

The end state should look like this:

``` text
YOU
 |
 +---- WhatsApp / Muse
 |          |
 |          v
 |    Muse reasoning specialist
 |          |
 |          v
 +---- OpenCode <-----------------------+
            |                            |
            | AI Delegation Gateway      |
            |                            |
            +---- Muse Spark ------------+
            |
            +---- Codex CLI
            |       |
            |       +-- Independent code review
            |       +-- Security review
            |       +-- QA and test strategy
            |       +-- Debugging hypotheses
            |
            +---- DeepSeek
            |       |
            |       +-- Main implementation
            |
            +---- Local Qwen / other models
                    |
                    +-- Cheap local subtasks
                    +-- Summarization
                    +-- Private processing
```

**The key principle: OpenCode owns the work; specialist agents provide
bounded contributions.**

Codex should not be treated as an unlimited free API or as a replacement
for the ChatGPT web interface. It is a separately running coding agent
that can authenticate with your ChatGPT account and use the Codex
allowance associated with that plan.

Start with Codex as a read-only reviewer. Once that works reliably,
expand it into security analysis, test planning and architecture review.

------------------------------------------------------------------------

## 14. Official documentation

Use these as the source of truth because CLI flags, plan allowances and
authentication behavior can change.

-   [Codex CLI documentation and
    quickstart](https://learn.chatgpt.com/docs/cli)
-   [Codex non-interactive mode
    (`codex exec`)](https://learn.chatgpt.com/docs/non-interactive-mode)
-   [Codex
    authentication](https://learn.chatgpt.com/docs/auth?surface=cli)
-   [Using Codex with your ChatGPT
    plan](https://help.openai.com/en/articles/11369540-using-codex-with-your-chatgpt-plan)
-   [OpenAI Codex CLI source
    repository](https://github.com/openai/codex)
-   [OpenCode documentation](https://opencode.ai/docs/)
