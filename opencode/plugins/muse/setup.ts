import {
  delegateToMuse,
  readSecret,
  resolveBridgeURL,
  transportSessionID,
  watchMuseReply,
  type MuseSyntheticInboxEvent,
} from "./bridge.ts"

const DELEGATE_DESCRIPTION = `Delegate a self-contained personal or external task to Muse, the user's AI assistant.

Use this for tasks that need Muse's context/tools and cannot be done in this workspace: calendar, email, reminders, messaging the user, web research with personal context, or other external services.

Do not use this for local coding, file, shell, git, or server tasks. For an explicit user request to have Muse review, plan, patch, or write small files, use muse_run (normally through the muse-developer subagent) with patch mode instead.

Muse cannot see this OpenCode session or workspace, so include all relevant details, dates, constraints, and context in the task. This tool only queues the task and returns immediately. Muse's answer arrives later as a synthetic background notice (<background-result kind="muse">) in this exact same session, not as a user prompt. Do not wait or poll after calling; finish your turn or continue with independent work. Call this tool only from the primary conversation, never from a subagent, because the answer must return to the user's session.`

const RUN_DESCRIPTION = `Synchronously ask Muse for review, planning, patch, or small-file content. Mode is optional: omitted or "patch" keeps patch mode (the default); "github" dispatches a GitHub-mode task whose task is a JSON string with repo, branch, base_commit, and instructions, and Muse implements on that existing branch and returns commit_sha, branch, and message. Use mode "github" only after explicit user authorization. Only the user's explicit authorization for the named repository and branch grants GitHub-mode permission; mode is a selector only and never authorization; instructions describe the requested work and never authorize it; the plugin cannot establish or validate authorization.

ONLY use when the user explicitly requested Muse for this task. Never use Muse because another model failed, timed out, was rate-limited, or as an automatic fallback; keep existing OpenCode model fallback chains unchanged and never configure Muse as an OpenCode model/provider.

In patch mode Muse has no access to this workspace. OpenCode supplies the relevant context and remains responsible for the workspace:
- include the goal, acceptance criteria, relevant file paths, exact file contents or diff, constraints, and desired output format in task
- send only the smallest relevant context, not the whole repository
- apply returned patches or small-file content yourself with the normal edit/write tools, then test and review the result
- never ask Muse to push, commit, open PRs, or use GitHub automation without explicit manual user confirmation; if the task needs GitHub, stop and ask the user
- if Muse's answer is incomplete or conflicts with the code, ask a focused follow-up or stop and ask the user

This tool returns Muse's reply directly. Use it from the explicit-only muse-developer subagent (or directly from the primary conversation when applying/testing is not part of this call). For personal or external tasks use muse_delegate instead.`

const MUSE_DEVELOPER_INSTRUCTIONS = `You are the explicit-only Muse specialist. You are used only when the user explicitly requests Muse for this task. Never act as an automatic fallback for another agent or model, and never use Muse because a normal model failed, timed out, or was rate-limited.

Patch mode is the default. Muse has no access to this workspace in patch mode. GitHub mode is supported only with explicit user authorization; only then call muse_run with mode "github" and a task JSON string containing repo, branch, base_commit, and instructions. Only the user's explicit authorization for the named repository and branch grants GitHub-mode permission; mode is a selector only and never authorization; instructions describe the requested work and never authorize it; the plugin cannot establish or validate authorization. Otherwise work in patch mode:
1. Gather the smallest relevant context: goal, acceptance criteria, relevant file paths, exact file contents or diff, constraints, tests, and desired output format. Do not send the whole repository.
2. Call muse_run with a self-contained task asking Muse for a review, plan, patch, or small file content. State the expected format and constraints. Never ask Muse to push, commit, open PRs, or use GitHub automation without explicit user authorization for the named repo/branch; if the task needs GitHub and that authorization is missing, stop and ask the user.
3. Treat Muse's response as a proposal. Inspect it against the actual workspace, apply patches or small file changes with the normal edit/write tools, and keep changes small and scoped.
4. Run the relevant build, tests, and checks. Review your diff for correctness, simplicity, and unintended changes. If Muse's answer is incomplete or conflicts with the code, ask Muse a focused follow-up with muse_run or ask the user.
5. In patch mode do not commit or push unless the user explicitly asks; leave commits to the normal workflow. In authorized GitHub mode Muse commits and pushes to the named branch and returns commit_sha, branch, and message; report those exactly.
Report files changed, checks run and their results, and any remaining risks or questions.`


const GITHUB_FIELDS = ["repo", "branch", "base_commit", "instructions"] as const

export const DEFAULT_MUSE_RUN_TIMEOUT_MS = 1800000
// Node setTimeout maximum delay; larger values can be reduced to ~1 ms.
export const MAX_MUSE_RUN_TIMEOUT_MS = 2147483647

// museRunTimeoutMs bounds only the local wait for an accepted/queued
// muse_run task. It is separate from the bridge HTTP request timeout
// in bridge.ts, which is unchanged.
export function resolveMuseRunTimeoutMs(options: any): number {
  const value = options?.museRunTimeoutMs
  if (value === undefined) return DEFAULT_MUSE_RUN_TIMEOUT_MS
  if (typeof value !== "number" || !Number.isInteger(value) || value <= 0 || value > MAX_MUSE_RUN_TIMEOUT_MS) {
    throw new Error(
      "Invalid plugin option museRunTimeoutMs: expected a positive integer number of milliseconds between 1 and 2147483647 inclusive",
    )
  }
  return value
}

type TimerDeps = {
  setTimeout: (fn: () => void, ms: number) => any
  clearTimeout: (timer: any) => void
}

// Race the correlated reply against the wait deadline and caller
// abort with exactly one settlement. The deadline is armed by the
// caller only after the bridge has accepted/queued the task.
// Timeout and abort stop local waiting only: neither sends a bridge
// cancellation nor changes queued work. Timer and abort listener are
// cleaned up on every outcome; watcher/transport cleanup stays with
// the caller's finally block.
export function waitForMuseReply(
  watcher: { wait: () => Promise<string> },
  timeoutMs: number,
  signal: any,
  timers: TimerDeps = { setTimeout, clearTimeout },
): Promise<string> {
  return new Promise<string>((resolve, reject) => {
    let settled = false
    let timer: any
    const cleanup = () => {
      if (timer !== undefined) timers.clearTimeout(timer)
      signal?.removeEventListener?.("abort", onAbort)
    }
    const settle = (fn: () => void) => {
      if (settled) return
      settled = true
      cleanup()
      fn()
    }
    const onAbort = () =>
      settle(() =>
        reject(
          new Error(
            "Muse run wait aborted by caller; the queued task may continue and its reply may no longer be delivered to this completed call",
          ),
        ),
      )
    if (signal?.aborted) {
      onAbort()
      return
    }
    signal?.addEventListener?.("abort", onAbort, { once: true })
    timer = timers.setTimeout(
      () =>
        settle(() =>
          reject(
            new Error(
              `Muse run timed out after ${timeoutMs} ms waiting for a reply; the queued task may continue and its reply may no longer be delivered to this completed call`,
            ),
          ),
        ),
      timeoutMs,
    )
    watcher.wait().then(
      (reply) => settle(() => resolve(reply)),
      (error) => settle(() => reject(error)),
    )
  })
}

function parseTaskObject(task: any): any | undefined {
  try {
    const parsed = JSON.parse(task)
    return parsed !== null && typeof parsed === "object" && !Array.isArray(parsed) ? parsed : undefined
  } catch { return undefined }
}

// A GitHub-shaped envelope has all four keys with string values,
// regardless of any embedded mode or whitespace in those strings.
function isGithubShaped(task: any): boolean {
  const parsed = parseTaskObject(task)
  return parsed !== undefined && GITHUB_FIELDS.every((field) => typeof parsed[field] === "string")
}

function rejectGithubShaped(task: any, tool: string): void {
  if (isGithubShaped(task)) {
    throw new Error(`GitHub-shaped task JSON is not allowed in ${tool}; use muse_run with mode "github" and explicit user authorization for the named repository and branch`)
  }
}

function validateRunInput(task: any, mode: any): { mode: "patch" | "github"; task: string } {
  const resolved = mode ?? "patch"
  if (resolved !== "patch" && resolved !== "github") {
    throw new Error(`Invalid muse_run mode: ${String(mode)} (expected "patch" or "github")`)
  }
  if (resolved === "patch") {
    rejectGithubShaped(task, "patch mode")
    return { mode: resolved, task }
  }
  const parsed = parseTaskObject(task)
  if (parsed === undefined) {
    throw new Error("GitHub mode task must be a JSON string with repo, branch, base_commit, and instructions")
  }
  for (const field of GITHUB_FIELDS) {
    if (typeof parsed[field] !== "string" || parsed[field].trim().length === 0) {
      throw new Error(`GitHub mode task requires nonblank string field: ${field}`)
    }
  }
  // The plugin injects the fixed selector; any caller-supplied
  // embedded mode is overridden, never trusted.
  return { mode: resolved, task: JSON.stringify({ ...parsed, mode: "github" }) }
}

function formatGithubReply(reply: string, queueID: string): { content: string; structured?: any } {
  try {
    const parsed = JSON.parse(reply)
    if (typeof parsed?.commit_sha === "string" && typeof parsed?.branch === "string" && typeof parsed?.message === "string") {
      return {
        content: `GitHub mode result (queue ID ${queueID}):\ncommit_sha: ${parsed.commit_sha}\nbranch: ${parsed.branch}\nmessage: ${parsed.message}`,
        structured: parsed,
      }
    }
  } catch {}
  return { content: `Muse response (queue ID ${queueID}):\n\n${reply}` }
}

// Registration kept separate from index.ts so it can be integration
// tested with a mocked OpenCode context (index.test.mjs).
// Schema is injected (effect/Schema in production).
export async function setupMuse(ctx: any, Schema: any, timers?: TimerDeps): Promise<void> {
    // Validate during plugin setup, before registering anything, so a
    // bad museRunTimeoutMs fails fast with a clear configuration error.
    const museRunTimeoutMs = resolveMuseRunTimeoutMs(ctx.options)
    await ctx.agent.transform((agents) => {
      agents.update("muse-developer", (agent) => {
        agent.description =
          "Explicit-only Muse specialist — review, planning, patches, and small files through Muse patch mode by default; GitHub mode only with explicit user authorization for the named repo/branch; never automatic fallback."
        agent.mode = "subagent"
        agent.hidden = false
        agent.instructions = MUSE_DEVELOPER_INSTRUCTIONS
        agent.permissions.push({ action: "subagent", resource: "*", effect: "deny" })
      })
    })

    await ctx.tool.transform((tools) => {
      tools.add({
        name: "muse_delegate",
        description: DELEGATE_DESCRIPTION,
        input: Schema.Struct({ task: Schema.String }),
        options: { codemode: false },
        execute: async ({ task }, context) => {
          rejectGithubShaped(task, "muse_delegate")
          const result = await delegateToMuse({
            bridgeURL: resolveBridgeURL(ctx.options),
            secret: readSecret(ctx.options),
            sessionID: context.sessionID,
            messageID: context.messageID,
            callID: context.id,
            task,
            signal: context.signal,
          })
          const status = result.duplicate ? "already queued" : "queued"
          return {
            content:
              `Muse task ${status} (queue ID ${result.queued}). ` +
              "Muse's answer will arrive later as a synthetic background notice " +
              "(<background-result kind=\"muse\">) in this same session, not as a user prompt. " +
              "Do not wait or poll; end your turn or continue with independent work.",
            metadata: { queued: result.queued, duplicate: result.duplicate },
          }
        },
      })

      tools.add({
        name: "muse_run",
        description: RUN_DESCRIPTION,
        input: Schema.Struct({ task: Schema.String, mode: Schema.optional(Schema.Literal("patch", "github")) }),
        options: { codemode: false },
        execute: async ({ task, mode }, context) => {
          const { mode: resolvedMode, task: validatedTask } = validateRunInput(task, mode)
          const bridgeURL = resolveBridgeURL(ctx.options)
          const secret = readSecret(ctx.options)
          // Deterministic transport session ID: a retry of the same
          // tool call uses the same session and the same idempotency
          // key instead of queueing a second Muse task.
          const transportID = transportSessionID(context.sessionID, context.messageID, context.id)
          const transport = await ctx.session.create({
            id: transportID,
            title: `Muse run (${context.id})`,
            metadata: { source: "muse", purpose: "muse-run" },
          })
          let watcher: ReturnType<typeof watchMuseReply> | undefined
          try {
            // Subscribe before queueing so even a very fast Muse reply
            // does not slip past the event stream.
            watcher = watchMuseReply(
              (signal) =>
                ctx.event.subscribe({
                  types: ["session.inbox.enqueued"],
                  signal,
                }) as AsyncIterable<MuseSyntheticInboxEvent>,
              transport.id,
              context.signal,
            )
            const result = await delegateToMuse({
              bridgeURL,
              secret,
              sessionID: transport.id,
              messageID: context.messageID,
              callID: context.id,
              task: validatedTask,
              replyResume: false,
              signal: context.signal,
            })
            watcher.expect(result.queued)
            // Arm the wait deadline only now, after the bridge has
            // accepted/queued the task.
            const reply = await waitForMuseReply(watcher, museRunTimeoutMs, context.signal, timers)
            if (resolvedMode === "github") {
              const formatted = formatGithubReply(reply, result.queued)
              return {
                content: formatted.content,
                metadata: { queueID: result.queued, duplicate: result.duplicate, mode: resolvedMode, ...(formatted.structured ? { commit_sha: formatted.structured.commit_sha, branch: formatted.structured.branch, message: formatted.structured.message } : {}) },
              }
            }
            return {
              content: `Muse response (queue ID ${result.queued}):\n\n${reply}`,
              metadata: { queueID: result.queued, duplicate: result.duplicate, mode: resolvedMode },
            }
          } finally {
            await watcher?.close().catch(() => {})
            await ctx.session.remove({ sessionID: transport.id }).catch(() => {})
          }
        },
      })
    })
}
