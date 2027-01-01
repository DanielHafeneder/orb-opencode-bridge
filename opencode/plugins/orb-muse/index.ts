import { Plugin } from "@opencode/plugin"
import { Schema } from "effect"
import { setupOrbMuse } from "./setup.ts"

export default Plugin.define({
  id: "orb-muse",
  async setup(ctx) {
    await setupOrbMuse(ctx, Schema)
  },
})
