import assert from "node:assert/strict"
import { createServer } from "node:http"
import test from "node:test"
import { setupMuse } from "./setup.ts"
import { transportSessionID } from "./bridge.ts"
import { syntheticEvent } from "./test-fixtures.mjs"

const SECRET = "opencode-plugin-test-secret-0123456789abcdef"
process.env.MUSE_TEST_SECRET = SECRET

const FakeSchema = {
  String: "string",
  Boolean: "boolean",
  Struct: (fields) => ({ fields }),
  Literal: (...values) => ({ literal: values }),
  optional: (schema) => ({ optional: schema }),
}

function fakeCtx(overrides = {}) {
  const calls = { agents: [], tools: [], created: [], removed: [], subscribed: [] }
  const ctx = {
    options: { secretEnv: "MUSE_TEST_SECRET", ...(overrides.options ?? {}) },
    agent: {
      transform: async (fn) => {
        const agents = {
          update: (id, mutate) => {
            const agent = { permissions: [] }
            mutate(agent)
            calls.agents.push({ id, agent })
          },
        }
        fn(agents)
      },
    },
    tool: {
      transform: async (fn) => {
        fn({ add: (tool) => calls.tools.push(tool) })
      },
    },
    session: {
      create: async (input) => {
        calls.created.push(input)
        if (overrides.createError) throw overrides.createError
        return { id: input.id }
      },
      remove: async (input) => {
        calls.removed.push(input)
        if (overrides.removeError) throw overrides.removeError
      },
    },
    event: {
      subscribe: (input) => {
        calls.subscribed.push(input)
        return overrides.events ?? (async function* () {})()
      },
    },
  }
  return { ctx, calls }
}

async function bridgeServer(handler) {
  const requests = []
  const server = createServer((req, res) => {
    let raw = ""
    req.setEncoding("utf8")
    req.on("data", (chunk) => (raw += chunk))
    req.on("end", () => {
      requests.push({ url: req.url, body: JSON.parse(raw) })
      handler(req, res)
    })
  })
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve))
  const { port } = server.address()
  return {
    url: `http://127.0.0.1:${port}`,
    requests,
    close: () => new Promise((resolve) => server.close(resolve)),
  }
}

const toolContext = {
  sessionID: "ses_user",
  messageID: "msg_1",
  id: "call_1",
  signal: undefined,
}

test("setup registers muse-developer agent and both tools", async () => {
  const { ctx, calls } = fakeCtx()
  await setupMuse(ctx, FakeSchema)
  assert.equal(calls.agents.length, 1)
  assert.equal(calls.agents[0].id, "muse-developer")
  assert.equal(calls.agents[0].agent.mode, "subagent")
  assert.equal(calls.agents[0].agent.hidden, false)
  assert.match(calls.agents[0].agent.instructions, /patch mode/)
  assert.deepEqual(calls.agents[0].agent.permissions, [
    { action: "subagent", resource: "*", effect: "deny" },
  ])
  assert.deepEqual(
    calls.tools.map((t) => t.name),
    ["muse_delegate", "muse_run"],
  )
  assert.deepEqual(calls.tools[0].input, { fields: { task: "string" } })
  assert.deepEqual(calls.tools[1].input, { fields: { task: "string", mode: { optional: { literal: ["patch", "github"] } } } })
  assert.match(calls.agents[0].agent.instructions, /Patch mode is the default/)
  assert.match(calls.agents[0].agent.instructions, /explicit authorization for the named repository and branch/)
  assert.match(calls.agents[0].agent.instructions, /instructions describe the requested work and never authorize/)
  assert.match(calls.agents[0].agent.instructions, /plugin cannot establish or validate authorization/)
  assert.match(calls.tools[1].description, /mode is a selector only and never authorization/)
  assert.match(calls.tools[1].description, /plugin cannot establish or validate authorization/)
  for (const tool of calls.tools) {
    assert.equal(tool.options.codemode, false)
    assert.equal(typeof tool.execute, "function")
  }
})

test("muse_delegate queues into the calling session", async () => {
  const bridge = await bridgeServer((_req, res) => {
    res.writeHead(202, { "Content-Type": "application/json" })
    res.end('{"queued":"q-1","duplicate":false}')
  })
  try {
    const { ctx, calls } = fakeCtx({ options: { bridgeURL: bridge.url } })
    await setupMuse(ctx, FakeSchema)
    const delegate = calls.tools.find((t) => t.name === "muse_delegate")
    const result = await delegate.execute({ task: "Dentist tomorrow?" }, toolContext)
    assert.match(result.content, /queue ID q-1/)
    assert.equal(bridge.requests[0].body.session_id, "ses_user")
    assert.equal("reply_resume" in bridge.requests[0].body, false)
    assert.equal(calls.created.length, 0)
  } finally {
    await bridge.close()
  }
})

test("muse_run creates transport session, correlates reply and cleans up", async () => {
  const bridge = await bridgeServer((_req, res) => {
    res.writeHead(202, { "Content-Type": "application/json" })
    res.end('{"queued":"q-run","duplicate":false}')
  })
  const transportID = transportSessionID("ses_user", "msg_1", "call_1")
  const events = (async function* () {
    yield syntheticEvent(transportID, "q-run", "Patch ok")
  })()
  try {
    const { ctx, calls } = fakeCtx({ options: { bridgeURL: bridge.url }, events })
    await setupMuse(ctx, FakeSchema)
    const run = calls.tools.find((t) => t.name === "muse_run")
    const result = await run.execute({ task: "Review" }, toolContext)
    assert.match(result.content, /Patch ok/)
    assert.equal(calls.created.length, 1)
    assert.equal(calls.created[0].id, transportID)
    assert.match(calls.created[0].id, /^ses_muse_[0-9a-f]{32}$/)
    assert.equal(bridge.requests[0].body.session_id, transportID)
    assert.equal(bridge.requests[0].body.reply_resume, false)
    assert.deepEqual(calls.removed, [{ sessionID: transportID }])
  } finally {
    await bridge.close()
  }
})

test("muse_run cleans up transport session when delegation fails", async () => {
  const bridge = await bridgeServer((_req, res) => {
    res.writeHead(403, { "Content-Type": "application/json" })
    res.end('{"error":"forbidden"}')
  })
  try {
    const { ctx, calls } = fakeCtx({ options: { bridgeURL: bridge.url } })
    await setupMuse(ctx, FakeSchema)
    const run = calls.tools.find((t) => t.name === "muse_run")
    await assert.rejects(run.execute({ task: "Review" }, toolContext), /HTTP 403/)
    assert.equal(calls.created.length, 1)
    assert.deepEqual(calls.removed, [{ sessionID: calls.created[0].id }])
  } finally {
    await bridge.close()
  }
})

test("muse_run propagates session-create failure without cleanup attempt", async () => {
  const { ctx, calls } = fakeCtx({ createError: new Error("create failed") })
  await setupMuse(ctx, FakeSchema)
  const run = calls.tools.find((t) => t.name === "muse_run")
  await assert.rejects(run.execute({ task: "Review" }, toolContext), /create failed/)
  assert.equal(calls.removed.length, 0)
  assert.equal(calls.subscribed.length, 0)
})

test("muse_run result survives cleanup failure", async () => {
  const bridge = await bridgeServer((_req, res) => {
    res.writeHead(202, { "Content-Type": "application/json" })
    res.end('{"queued":"q-run","duplicate":false}')
  })
  const transportID = transportSessionID("ses_user", "msg_1", "call_1")
  const events = (async function* () {
    yield syntheticEvent(transportID, "q-run", "Reply")
  })()
  try {
    const { ctx, calls } = fakeCtx({
      options: { bridgeURL: bridge.url },
      events,
      removeError: new Error("remove failed"),
    })
    await setupMuse(ctx, FakeSchema)
    const run = calls.tools.find((t) => t.name === "muse_run")
    const result = await run.execute({ task: "Review" }, toolContext)
    assert.match(result.content, /Reply/)
    assert.equal(calls.removed.length, 1)
  } finally {
    await bridge.close()
  }
})

test("muse_run explicit patch mode keeps patch flow", async () => {
  const bridge = await bridgeServer((_req, res) => { res.writeHead(202, {"Content-Type":"application/json"}); res.end('{"queued":"q-patch","duplicate":false}') })
  const transportID = transportSessionID("ses_user", "msg_1", "call_1")
  const events = (async function* () { yield syntheticEvent(transportID, "q-patch", "Patch reply") })()
  try {
    const { ctx, calls } = fakeCtx({ options: { bridgeURL: bridge.url }, events }); await setupMuse(ctx, FakeSchema)
    const run = calls.tools.find((t) => t.name === "muse_run")
    const result = await run.execute({ task: "Review", mode: "patch" }, toolContext)
    assert.match(result.content, /Patch reply/); assert.equal(result.metadata.mode, "patch")
  } finally { await bridge.close() }
})

test("muse_run github mode formats structured result", async () => {
  const bridge = await bridgeServer((_req, res) => { res.writeHead(202, {"Content-Type":"application/json"}); res.end('{"queued":"q-gh","duplicate":false}') })
  const transportID = transportSessionID("ses_user", "msg_1", "call_1")
  const reply = JSON.stringify({ commit_sha: "abc123", branch: "feat/x", message: "feat: x" })
  const events = (async function* () { yield syntheticEvent(transportID, "q-gh", reply) })()
  try {
    const { ctx, calls } = fakeCtx({ options: { bridgeURL: bridge.url }, events }); await setupMuse(ctx, FakeSchema)
    const run = calls.tools.find((t) => t.name === "muse_run")
    const task = JSON.stringify({ repo: "o/r", branch: "feat/x", base_commit: "base", instructions: "Do it" })
    const result = await run.execute({ task, mode: "github" }, toolContext)
    assert.match(result.content, /GitHub mode result/); assert.match(result.content, /commit_sha: abc123/)
    assert.equal(result.metadata.commit_sha, "abc123"); assert.equal(bridge.requests.length, 1)
    const queued = JSON.parse(bridge.requests[0].body.text)
    assert.equal(queued.repo, "o/r"); assert.equal(queued.branch, "feat/x")
    assert.equal(queued.base_commit, "base"); assert.equal(queued.instructions, "Do it"); assert.equal(queued.mode, "github")
    assert.deepEqual(calls.removed, [{ sessionID: transportID }])
  } finally { await bridge.close() }
})

test("muse_run github mode returns raw fallback for unstructured reply", async () => {
  const bridge = await bridgeServer((_req, res) => { res.writeHead(202, {"Content-Type":"application/json"}); res.end('{"queued":"q-raw","duplicate":false}') })
  const transportID = transportSessionID("ses_user", "msg_1", "call_1")
  const events = (async function* () { yield syntheticEvent(transportID, "q-raw", '{"error":"nope","branch":"feat/x"}') })()
  try {
    const { ctx, calls } = fakeCtx({ options: { bridgeURL: bridge.url }, events }); await setupMuse(ctx, FakeSchema)
    const run = calls.tools.find((t) => t.name === "muse_run")
    const task = JSON.stringify({ repo: "o/r", branch: "feat/x", base_commit: "base", instructions: "Do it" })
    const result = await run.execute({ task, mode: "github" }, toolContext)
    assert.match(result.content, /Muse response/); assert.match(result.content, /"error":"nope"/)
    assert.equal(result.metadata.commit_sha, undefined)
  } finally { await bridge.close() }
})

test("muse_run rejects invalid mode and github inputs before queueing", async () => {
  const { ctx, calls } = fakeCtx(); await setupMuse(ctx, FakeSchema)
  const run = calls.tools.find((t) => t.name === "muse_run")
  await assert.rejects(run.execute({ task: "Review", mode: "auto" }, toolContext), /Invalid muse_run mode/)
  await assert.rejects(run.execute({ task: "not json", mode: "github" }, toolContext), /JSON string/)
  await assert.rejects(run.execute({ task: JSON.stringify({ repo: "o/r", branch: "feat/x" }), mode: "github" }, toolContext), /base_commit/)
  await assert.rejects(run.execute({ task: JSON.stringify({ repo: "o/r", branch: "feat/x", base_commit: 1, instructions: "x" }), mode: "github" }, toolContext), /base_commit/)
  assert.equal(calls.created.length, 0); assert.equal(calls.subscribed.length, 0)
})

test("github mode overrides caller-supplied embedded mode", async () => {
  for (const embedded of [undefined, "patch", "github", "auto"]) {
    const bridge = await bridgeServer((_req, res) => { res.writeHead(202, {"Content-Type":"application/json"}); res.end('{"queued":"q-gh2","duplicate":false}') })
    const transportID = transportSessionID("ses_user", "msg_1", "call_1")
    const reply = JSON.stringify({ commit_sha: "abc", branch: "feat/x", message: "feat: x" })
    const events = (async function* () { yield syntheticEvent(transportID, "q-gh2", reply) })()
    try {
      const { ctx, calls } = fakeCtx({ options: { bridgeURL: bridge.url }, events }); await setupMuse(ctx, FakeSchema)
      const run = calls.tools.find((t) => t.name === "muse_run")
      const task = JSON.stringify({ repo: "o/r", branch: "feat/x", base_commit: "base", instructions: "Do it", ...(embedded === undefined ? {} : { mode: embedded }) })
      await run.execute({ task, mode: "github" }, toolContext)
      assert.equal(JSON.parse(bridge.requests[0].body.text).mode, "github")
    } finally { await bridge.close() }
  }
})

test("patch, omitted mode and delegate reject github-shaped JSON before bridge", async () => {
  const { ctx, calls } = fakeCtx(); await setupMuse(ctx, FakeSchema)
  const run = calls.tools.find((t) => t.name === "muse_run")
  const delegate = calls.tools.find((t) => t.name === "muse_delegate")
  for (const embedded of [undefined, "patch", "github", "auto"]) {
    const task = JSON.stringify({ repo: "o/r", branch: "feat/x", base_commit: "base", instructions: "Do it", ...(embedded === undefined ? {} : { mode: embedded }) })
    await assert.rejects(run.execute({ task }, toolContext), /GitHub-shaped/)
    await assert.rejects(run.execute({ task, mode: "patch" }, toolContext), /GitHub-shaped/)
    await assert.rejects(delegate.execute({ task }, toolContext), /GitHub-shaped/)
  }
  const blank = JSON.stringify({ repo: " ", branch: "feat/x", base_commit: "base", instructions: "Do it" })
  await assert.rejects(run.execute({ task: blank, mode: "patch" }, toolContext), /GitHub-shaped/)
  await assert.rejects(delegate.execute({ task: blank }, toolContext), /GitHub-shaped/)
  assert.equal(calls.created.length, 0); assert.equal(calls.subscribed.length, 0)
})

test("github mode rejects malformed, nonobject and blank fields before queueing", async () => {
  const { ctx, calls } = fakeCtx(); await setupMuse(ctx, FakeSchema)
  const run = calls.tools.find((t) => t.name === "muse_run")
  await assert.rejects(run.execute({ task: "[]", mode: "github" }, toolContext), /JSON string/)
  await assert.rejects(run.execute({ task: '"x"', mode: "github" }, toolContext), /JSON string/)
  await assert.rejects(run.execute({ task: "null", mode: "github" }, toolContext), /JSON string/)
  for (const field of ["repo", "branch", "base_commit", "instructions"]) {
    const obj = { repo: "o/r", branch: "feat/x", base_commit: "base", instructions: "Do it" }
    obj[field] = "  "
    await assert.rejects(run.execute({ task: JSON.stringify(obj), mode: "github" }, toolContext), new RegExp(field))
  }
  assert.equal(calls.created.length, 0); assert.equal(calls.subscribed.length, 0)
})

test("index.ts wires Plugin.define with setupMuse (static)", async () => {
  // Limitation: index.ts imports @opencode/plugin and effect, which are not
  // installed here, so the actual Plugin.define entry point cannot run.
  // The wiring is checked in the source; behaviour itself is covered
  // above through setupMuse() with a mocked context.
  const { readFile } = await import("node:fs/promises")
  const src = await readFile(new URL("./index.ts", import.meta.url), "utf8")
  assert.match(src, /Plugin\.define\(\{/)
  assert.match(src, /id:\s*"muse"/)
  assert.match(src, /await setupMuse\(ctx, Schema\)/)
})
