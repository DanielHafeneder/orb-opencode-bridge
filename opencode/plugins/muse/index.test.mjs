import assert from "node:assert/strict"
import { createServer } from "node:http"
import test from "node:test"
import { setupMuse, resolveMuseRunTimeoutMs, waitForMuseReply, DEFAULT_MUSE_RUN_TIMEOUT_MS } from "./setup.ts"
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
        return typeof overrides.events === "function" ? overrides.events(input) : overrides.events ?? (async function* () {})()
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


// --- Task 2: museRunTimeoutMs wait timeout ---

function fakeTimers() {
  const scheduled = []
  return {
    scheduled,
    setTimeout: (fn, ms) => {
      const timer = { fn, ms, cleared: false, fired: false }
      scheduled.push(timer)
      return timer
    },
    clearTimeout: (timer) => { timer.cleared = true },
    fire: (timer) => { timer.fired = true; timer.fn() },
  }
}

function fakeSignal() {
  const listeners = new Set()
  return {
    aborted: false,
    listeners,
    addEventListener: (type, fn) => { if (type === "abort") listeners.add(fn) },
    removeEventListener: (type, fn) => { if (type === "abort") listeners.delete(fn) },
    abort() {
      this.aborted = true
      for (const fn of [...listeners]) fn()
    },
  }
}

function controllableEvents() {
  const queue = []
  let notify
  const iterable = {
    [Symbol.asyncIterator]() {
      return {
        next: () =>
          queue.length
            ? Promise.resolve({ value: queue.shift(), done: false })
            : new Promise((resolve) => { notify = resolve }),
        return: async () => {
          if (notify) { const n = notify; notify = undefined; n({ done: true }) }
          return { done: true }
        },
      }
    },
  }
  return {
    iterable,
    push(event) {
      if (notify) { const n = notify; notify = undefined; n({ value: event, done: false }) }
      else queue.push(event)
    },
  }
}

const tick = () => new Promise((resolve) => setImmediate(resolve))

test("museRunTimeoutMs defaults to 1800000 and accepts positive integers", () => {
  assert.equal(DEFAULT_MUSE_RUN_TIMEOUT_MS, 1800000)
  assert.equal(resolveMuseRunTimeoutMs({}), 1800000)
  assert.equal(resolveMuseRunTimeoutMs(undefined), 1800000)
  assert.equal(resolveMuseRunTimeoutMs({ museRunTimeoutMs: 1 }), 1)
  assert.equal(resolveMuseRunTimeoutMs({ museRunTimeoutMs: 1234 }), 1234)
  assert.equal(resolveMuseRunTimeoutMs({ museRunTimeoutMs: 2147483647 }), 2147483647)
})

test("setup rejects invalid museRunTimeoutMs before registering", async () => {
  for (const value of [0, -1, 2147483648, 1.5, "1000", Number.NaN, Number.POSITIVE_INFINITY, null, true]) {
    const { ctx, calls } = fakeCtx({ options: { museRunTimeoutMs: value } })
    await assert.rejects(setupMuse(ctx, FakeSchema), /museRunTimeoutMs.*positive integer/)
    assert.equal(calls.agents.length, 0)
    assert.equal(calls.tools.length, 0)
  }
})

test("waitForMuseReply reply before deadline settles once and cleans up", async () => {
  const timers = fakeTimers()
  const signal = fakeSignal()
  let resolveReply
  const watcher = { wait: () => new Promise((resolve) => { resolveReply = resolve }) }
  const pending = waitForMuseReply(watcher, 5000, signal, timers)
  assert.equal(timers.scheduled.length, 1)
  assert.equal(timers.scheduled[0].ms, 5000)
  assert.equal(signal.listeners.size, 1)
  resolveReply("ok")
  assert.equal(await pending, "ok")
  assert.equal(timers.scheduled[0].cleared, true)
  assert.equal(signal.listeners.size, 0)
  timers.fire(timers.scheduled[0])
  assert.equal(await pending, "ok")
})

test("waitForMuseReply deadline before reply times out locally and cleans up", async () => {
  const timers = fakeTimers()
  const signal = fakeSignal()
  let resolveReply
  const watcher = { wait: () => new Promise((resolve) => { resolveReply = resolve }) }
  const pending = waitForMuseReply(watcher, 5000, signal, timers)
  const assertion = assert.rejects(pending, /timed out after 5000 ms.*queued task may continue.*may no longer be delivered/)
  timers.fire(timers.scheduled[0])
  await assertion
  assert.equal(signal.listeners.size, 0)
  resolveReply("late")
  await tick()
  await assert.rejects(pending, /timed out/)
})

test("waitForMuseReply caller abort stops local waiting and cleans up", async () => {
  const timers = fakeTimers()
  const signal = fakeSignal()
  const watcher = { wait: () => new Promise(() => {}) }
  const pending = waitForMuseReply(watcher, 5000, signal, timers)
  const assertion = assert.rejects(pending, /aborted by caller.*queued task may continue/)
  signal.abort()
  await assertion
  assert.equal(timers.scheduled[0].cleared, true)
  assert.equal(signal.listeners.size, 0)
})

test("waitForMuseReply reply/deadline race settles exactly once both orders", async () => {
  for (const order of ["reply-first", "deadline-first"]) {
    const timers = fakeTimers()
    const signal = fakeSignal()
    let resolveReply
    const watcher = { wait: () => new Promise((resolve) => { resolveReply = resolve }) }
    const pending = waitForMuseReply(watcher, 5000, signal, timers)
    let settlements = 0
    pending.then(() => settlements++, () => settlements++)
    if (order === "reply-first") {
      resolveReply("won")
      await tick()
      timers.fire(timers.scheduled[0])
      assert.equal(await pending, "won")
    } else {
      timers.fire(timers.scheduled[0])
      resolveReply("late")
      await assert.rejects(pending, /timed out/)
    }
    await tick()
    assert.equal(settlements, 1)
    assert.equal(signal.listeners.size, 0)
  }
})

test("muse_run arms default deadline only after bridge acceptance, reply cleans up", async () => {
  let releaseBridge
  let requestSeen
  const seen = new Promise((resolve) => { requestSeen = resolve })
  const bridge = await bridgeServer((_req, res) => {
    requestSeen()
    releaseBridge = () => {
      res.writeHead(202, { "Content-Type": "application/json" })
      res.end('{"queued":"q-wait","duplicate":false}')
    }
  })
  const transportID = transportSessionID("ses_user", "msg_1", "call_1")
  const events = controllableEvents()
  const timers = fakeTimers()
  const signal = fakeSignal()
  try {
    const { ctx, calls } = fakeCtx({ options: { bridgeURL: bridge.url }, events: events.iterable })
    await setupMuse(ctx, FakeSchema, timers)
    const run = calls.tools.find((t) => t.name === "muse_run")
    const pending = run.execute({ task: "Review" }, { ...toolContext, signal })
    await seen
    await tick()
    assert.equal(timers.scheduled.length, 0, "deadline must not be armed before acceptance")
    releaseBridge()
    for (let i = 0; i < 50 && timers.scheduled.length === 0; i++) await tick()
    assert.equal(timers.scheduled.length, 1)
    assert.equal(timers.scheduled[0].ms, 1800000)
    events.push(syntheticEvent(transportID, "q-wait", "Done"))
    const result = await pending
    assert.match(result.content, /Done/)
    assert.equal(timers.scheduled[0].cleared, true)
    assert.deepEqual(calls.removed, [{ sessionID: transportID }])
  } finally {
    await bridge.close()
  }
})

test("muse_run timeout after acceptance cleans watcher and transport, no cancellation request", async () => {
  const bridge = await bridgeServer((_req, res) => {
    res.writeHead(202, { "Content-Type": "application/json" })
    res.end('{"queued":"q-timeout","duplicate":false}')
  })
  const transportID = transportSessionID("ses_user", "msg_1", "call_1")
  const events = controllableEvents()
  const timers = fakeTimers()
  try {
    const { ctx, calls } = fakeCtx({
      options: { bridgeURL: bridge.url, museRunTimeoutMs: 1234 },
      events: events.iterable,
    })
    await setupMuse(ctx, FakeSchema, timers)
    const run = calls.tools.find((t) => t.name === "muse_run")
    const pending = run.execute({ task: "Review" }, toolContext)
    for (let i = 0; i < 50 && timers.scheduled.length === 0; i++) await tick()
    assert.equal(timers.scheduled[0].ms, 1234)
    const assertion = assert.rejects(pending, /timed out after 1234 ms.*queued task may continue/)
    timers.fire(timers.scheduled[0])
    await assertion
    assert.deepEqual(calls.removed, [{ sessionID: transportID }])
    assert.equal(bridge.requests.length, 1, "timeout must not send a bridge cancellation")
  } finally {
    await bridge.close()
  }
})

test("muse_run same tool-call identity dedupes, new call is distinct", async () => {
  const bridge = await bridgeServer((_req, res) => {
    res.writeHead(202, { "Content-Type": "application/json" })
    res.end('{"queued":"q-idem","duplicate":false}')
  })
  try {
    const { ctx, calls } = fakeCtx({
      options: { bridgeURL: bridge.url },
      events: (input) => (async function* () {
        yield syntheticEvent(calls.created[calls.created.length - 1].id, "q-idem", "Reply")
      })(),
    })
    await setupMuse(ctx, FakeSchema)
    const run = calls.tools.find((t) => t.name === "muse_run")
    await run.execute({ task: "Review" }, toolContext)
    await run.execute({ task: "Review" }, toolContext)
    await run.execute({ task: "Review" }, { ...toolContext, id: "call_2" })
    assert.equal(bridge.requests[0].body.idempotency_key, bridge.requests[1].body.idempotency_key)
    assert.equal(bridge.requests[0].body.session_id, bridge.requests[1].body.session_id)
    assert.notEqual(bridge.requests[0].body.idempotency_key, bridge.requests[2].body.idempotency_key)
    assert.notEqual(bridge.requests[0].body.session_id, bridge.requests[2].body.session_id)
  } finally {
    await bridge.close()
  }
})
