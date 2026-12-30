import { Plugin } from "@opencode/plugin"
import { Schema } from "effect"
import { delegateToMuse, readSecret, resolveBridgeURL } from "./bridge.ts"

const TOOL_DESCRIPTION = `Delegate a self-contained task to Muse, the user's personal AI assistant.

Use this for personal or external tasks that need Muse's context/tools and cannot be done in this workspace: calendar, email, reminders, messaging the user, web research with personal context, or other external services.

Do not use this for local coding, file, shell, git, or server tasks.

Muse cannot see this OpenCode session or workspace, so include all relevant details, dates, constraints, and context in the task. This tool only queues the task and returns immediately. Muse's answer arrives later as a new prompt in this exact same session. Do not wait or poll after calling; finish your turn or continue with independent work. Call this tool only from the primary conversation, never from a subagent, because the answer must return to the user's session.`

export default Plugin.define({
  id: "orb-muse",
  async setup(ctx) {
    await ctx.tool.transform((tools) => {
      tools.add({
        name: "muse_delegate",
        description: TOOL_DESCRIPTION,
        input: Schema.Struct({ task: Schema.String }),
        options: { codemode: false },
        execute: async ({ task }, context) => {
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
              "Muse's answer will arrive later as a new prompt in this same session. " +
              "Do not wait or poll; end your turn or continue with independent work.",
            metadata: { queued: result.queued, duplicate: result.duplicate },
          }
        },
      })
    })
  },
})
