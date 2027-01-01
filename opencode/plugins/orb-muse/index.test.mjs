import assert from "node:assert/strict"
import { createServer } from "node:http"
import test from "node:test"
import { setupOrbMuse } from "./setup.ts"
import { transportSessionID } from "./bridge.ts"

const SECRET = "opencode-plugin-test-secret-0123456789abcdef"
process.env.ORB_TEST_SECRET = SECRET

const FakeSchema = {
  String: "string",
  Struct: (fields) => ({ fields }),
}

function fakeCtx(overrides = {}) {
  const calls = { agents: [], tools: [], created: [], removed: [], subscribed: [] }
  const ctx = {
    options: { secretEnv: "ORB_TEST_SECRET", ...(overrides.options ?? {}) },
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
  await setupOrbMuse(ctx, FakeSchema)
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
  for (const tool of calls.tools) {
    assert.deepEqual(tool.input, { fields: { task: "string" } })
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
    await setupOrbMuse(ctx, FakeSchema)
    const delegate = calls.tools.find((t) => t.name === "muse_delegate")
    const result = await delegate.execute({ task: "Termin morgen?" }, toolContext)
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
    yield {
      type: "session.inbox.enqueued",
      data: {
        sessionID: transportID,
        item: {
          type: "synthetic",
          payload: {
            text: '<background-result kind="muse" queue="q-run" state="completed">\nPatch ok\n</background-result>',
            metadata: { source: "orb-muse", queueID: "q-run" },
          },
        },
      },
    }
  })()
  try {
    const { ctx, calls } = fakeCtx({ options: { bridgeURL: bridge.url }, events })
    await setupOrbMuse(ctx, FakeSchema)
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
    await setupOrbMuse(ctx, FakeSchema)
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
  await setupOrbMuse(ctx, FakeSchema)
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
    yield {
      type: "session.inbox.enqueued",
      data: {
        sessionID: transportID,
        item: {
          type: "synthetic",
          payload: {
            text: '<background-result kind="muse" queue="q-run" state="completed">\nAntwort\n</background-result>',
            metadata: { source: "orb-muse", queueID: "q-run" },
          },
        },
      },
    }
  })()
  try {
    const { ctx, calls } = fakeCtx({
      options: { bridgeURL: bridge.url },
      events,
      removeError: new Error("remove failed"),
    })
    await setupOrbMuse(ctx, FakeSchema)
    const run = calls.tools.find((t) => t.name === "muse_run")
    const result = await run.execute({ task: "Review" }, toolContext)
    assert.match(result.content, /Antwort/)
    assert.equal(calls.removed.length, 1)
  } finally {
    await bridge.close()
  }
})

test("index.ts verdrahtet Plugin.define mit setupOrbMuse (statisch)", async () => {
  // Einschränkung: index.ts importiert @opencode/plugin und effect, die hier
  // nicht installiert sind; der eigentliche Plugin.define-Einstieg kann daher
  // nicht ausgeführt werden. Geprüft wird die Verdrahtung im Quelltext,
  // das Verhalten selbst über setupOrbMuse() mit gemocktem Kontext oben.
  const { readFile } = await import("node:fs/promises")
  const src = await readFile(new URL("./index.ts", import.meta.url), "utf8")
  assert.match(src, /Plugin\.define\(\{/)
  assert.match(src, /id:\s*"orb-muse"/)
  assert.match(src, /await setupOrbMuse\(ctx, Schema\)/)
})
