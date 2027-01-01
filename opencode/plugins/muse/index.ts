import { Plugin } from "@opencode/plugin"
import { Schema } from "effect"
import { setupMuse } from "./setup.ts"

export default Plugin.define({
  id: "muse",
  async setup(ctx) {
    await setupMuse(ctx, Schema)
  },
})
