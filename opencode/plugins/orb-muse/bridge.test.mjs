import assert from "node:assert/strict"
import { createServer } from "node:http"
import test from "node:test"
import {
  delegateToMuse,
  idempotencyKey,
  signRequest,
  transportSessionID,
  unwrapMuseReply,
  watchMuseReply,
} from "./bridge.ts"

const SECRET = "opencode-plugin-test-secret-0123456789abcdef"

test("HMAC v2 signature matches bridge format", () => {
  const signature = signRequest(
    "secret",
    "POST",
    "/webhook/opencode",
    123,
    "abcdefghijklmnop",
    '{"a":1}',
  )
  assert.equal(
    signature,
    "sha256=120eb415e8c85cb080aa75ffca4b35cfb6dc7f41d83138fc3b79f4218ff884ee",
  )
})

test("idempotency key is deterministic and scoped to call context", () => {
  const a = idempotencyKey("ses_1", "msg_1", "call_1")
  assert.equal(a, idempotencyKey("ses_1", "msg_1", "call_1"))
  assert.notEqual(a, idempotencyKey("ses_1", "msg_1", "call_2"))
  assert.match(a, /^muse:[0-9a-f]{64}$/)
})

test("transport session ID is deterministic and scoped to call context", () => {
  const a = transportSessionID("ses_1", "msg_1", "call_1")
  assert.equal(a, transportSessionID("ses_1", "msg_1", "call_1"))
  assert.notEqual(a, transportSessionID("ses_1", "msg_1", "call_2"))
  assert.match(a, /^ses_muse_[0-9a-f]{32}$/)
})

test("delegates with signed body and deduplicates retries", async () => {
  const requests = []
  const server = createServer((req, res) => {
    let raw = ""
    req.setEncoding("utf8")
    req.on("data", (chunk) => (raw += chunk))
    req.on("end", () => {
      requests.push({
        method: req.method,
        url: req.url,
        headers: req.headers,
        body: raw,
      })
      const expected = signRequest(
        SECRET,
        "POST",
        "/webhook/opencode",
        Number(req.headers["x-timestamp"]),
        String(req.headers["x-nonce"]),
        raw,
      )
      if (req.headers["x-signature"] !== expected) {
        res.writeHead(401, { "Content-Type": "application/json" })
        res.end('{"error":"ungueltige Signatur"}')
        return
      }
      res.writeHead(202, { "Content-Type": "application/json" })
      res.end(JSON.stringify({ queued: "queue-1", direction: "to_orb", duplicate: requests.length > 1 }))
    })
  })
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve))
  const address = server.address()
  assert.ok(address && typeof address === "object")
  const bridgeURL = `http://127.0.0.1:${address.port}`
  try {
    const input = {
      bridgeURL,
      secret: SECRET,
      sessionID: "ses_test",
      messageID: "msg_test",
      callID: "call_test",
      task: "Remind me tomorrow",
    }
    const first = await delegateToMuse(input)
    const second = await delegateToMuse(input)
    assert.deepEqual(first, { queued: "queue-1", duplicate: false })
    assert.deepEqual(second, { queued: "queue-1", duplicate: true })
    assert.equal(requests.length, 2)
    assert.equal(requests[0].method, "POST")
    assert.equal(requests[0].url, "/webhook/opencode")
    const body = JSON.parse(requests[0].body)
    assert.equal(body.kind, "result")
    assert.equal(body.text, "Remind me tomorrow")
    assert.equal(body.session_id, "ses_test")
    assert.equal(body.idempotency_key, idempotencyKey("ses_test", "msg_test", "call_test"))
    assert.equal("reply_resume" in body, false)
    assert.notEqual(requests[0].headers["x-nonce"], requests[1].headers["x-nonce"])
  } finally {
    await new Promise((resolve) => server.close(resolve))
  }
})

test("sends reply_resume=false for synchronous transport tasks", async () => {
  let body
  const server = createServer((req, res) => {
    let raw = ""
    req.setEncoding("utf8")
    req.on("data", (chunk) => (raw += chunk))
    req.on("end", () => {
      body = JSON.parse(raw)
      res.writeHead(202, { "Content-Type": "application/json" })
      res.end('{"queued":"queue-transport","direction":"to_orb","duplicate":false}')
    })
  })
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve))
  const address = server.address()
  assert.ok(address && typeof address === "object")
  try {
    const result = await delegateToMuse({
      bridgeURL: `http://127.0.0.1:${address.port}`,
      secret: SECRET,
      sessionID: "ses_transport",
      messageID: "msg_test",
      callID: "call_test",
      task: "Review this patch",
      replyResume: false,
    })
    assert.deepEqual(result, { queued: "queue-transport", duplicate: false })
    assert.equal(body.kind, "result")
    assert.equal(body.session_id, "ses_transport")
    assert.equal(body.reply_resume, false)
  } finally {
    await new Promise((resolve) => server.close(resolve))
  }
})

test("definite 4xx rejection is not retried", async () => {
  let calls = 0
  const server = createServer((_req, res) => {
    calls++
    res.writeHead(403, { "Content-Type": "application/json" })
    res.end('{"error":"forbidden"}')
  })
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve))
  const address = server.address()
  assert.ok(address && typeof address === "object")
  try {
    await assert.rejects(
      delegateToMuse({
        bridgeURL: `http://127.0.0.1:${address.port}`,
        secret: SECRET,
        sessionID: "ses_test",
        messageID: "msg_test",
        callID: "call_test",
        task: "nope",
      }),
      /HTTP 403/,
    )
    assert.equal(calls, 1)
  } finally {
    await new Promise((resolve) => server.close(resolve))
  }
})

function syntheticEvent(sessionID, queueID, text, metadata = {}) {
  return {
    type: "session.inbox.enqueued",
    data: {
      sessionID,
      inboxID: `msg_${queueID}`,
      item: {
        type: "synthetic",
        payload: {
          text: `<background-result kind="muse" queue="${queueID}" state="completed">\n${text}\n</background-result>`,
          description: `Muse-Antwort (Queue-ID ${queueID})`,
          metadata: { source: "orb-muse", queueID, ...metadata },
        },
      },
    },
  }
}

function controlledInbox() {
  let pending
  let closed = false
  const queued = []
  const finishPending = () => {
    if (!pending) return
    const resolve = pending
    pending = undefined
    resolve({ done: true, value: undefined })
  }
  return {
    subscribe(signal) {
      return {
        [Symbol.asyncIterator]() {
          signal.addEventListener("abort", () => {
            closed = true
            finishPending()
          })
          return {
            next() {
              if (queued.length) return Promise.resolve({ done: false, value: queued.shift() })
              if (closed) return Promise.resolve({ done: true, value: undefined })
              return new Promise((resolve) => (pending = resolve))
            },
            return() {
              closed = true
              finishPending()
              return Promise.resolve({ done: true, value: undefined })
            },
          }
        },
      }
    },
    push(value) {
      if (pending) {
        const resolve = pending
        pending = undefined
        resolve({ done: false, value })
        return
      }
      queued.push(value)
    },
    end() {
      closed = true
      finishPending()
    },
    get pending() {
      return pending !== undefined
    },
  }
}

async function waitForPending(control) {
  for (let attempt = 0; attempt < 100; attempt++) {
    if (control.pending) return
    await Promise.resolve()
  }
  assert.fail("event subscriber did not request the next event")
}

test("unwrapMuseReply removes only the matching wrapper", () => {
  const wrapped = '<background-result kind="muse" queue="queue-1" state="completed">\nAntwort\n</background-result>'
  assert.equal(unwrapMuseReply(wrapped, "queue-1"), "Antwort")
  assert.equal(unwrapMuseReply(wrapped, "queue-2"), wrapped)
  assert.equal(unwrapMuseReply("Klartext", "queue-1"), "Klartext")
})

test("watchMuseReply correlates transport session, source and queue ID", async () => {
  const control = controlledInbox()
  const watcher = watchMuseReply(control.subscribe, "ses_transport")
  watcher.expect("queue-1")
  control.push({
    type: "session.inbox.enqueued",
    data: {
      sessionID: "ses_other",
      item: { type: "synthetic", payload: { text: "falsch", metadata: { source: "orb-muse", queueID: "queue-1" } } },
    },
  })
  control.push(syntheticEvent("ses_transport", "queue-other", "falsch"))
  control.push({
    type: "session.inbox.enqueued",
    data: {
      sessionID: "ses_transport",
      item: { type: "synthetic", payload: { text: "falsch", metadata: { source: "other", queueID: "queue-1" } } },
    },
  })
  control.push({
    type: "session.inbox.enqueued",
    data: {
      sessionID: "ses_transport",
      item: { type: "user", payload: { text: "falsch" } },
    },
  })
  control.push(syntheticEvent("ses_transport", "queue-1", "Antwort"))
  assert.equal(await watcher.wait(), "Antwort")
  await watcher.close()
  assert.equal(control.pending, false)
})

test("watchMuseReply buffers a fast reply before expect", async () => {
  const control = controlledInbox()
  const watcher = watchMuseReply(control.subscribe, "ses_transport")
  control.push(syntheticEvent("ses_transport", "queue-early", "fruehe Antwort"))
  await waitForPending(control)
  watcher.expect("queue-early")
  assert.equal(await watcher.wait(), "fruehe Antwort")
  await watcher.close()
})

test("watchMuseReply rejects on abort and on stream end without reply", async () => {
  const control = controlledInbox()
  const abortController = new AbortController()
  const aborted = watchMuseReply(control.subscribe, "ses_transport", abortController.signal)
  aborted.expect("queue-1")
  abortController.abort()
  await assert.rejects(aborted.wait(), /abgebrochen/)
  await aborted.close()

  const ended = watchMuseReply(async function* () {}, "ses_transport")
  ended.expect("queue-2")
  await assert.rejects(ended.wait(), /Stream beendet/)
  await ended.close()
})

test("watchMuseReply close times out on a stream that ignores abort", async () => {
  let abortSeen = false
  const stuck = (signal) => ({
    [Symbol.asyncIterator]() {
      signal.addEventListener("abort", () => (abortSeen = true))
      return {
        // next() und return() kehren nie zurueck: der Stream ignoriert
        // das Abort-Signal vollstaendig.
        next: () => new Promise(() => {}),
        return: () => new Promise(() => {}),
      }
    },
  })
  const watcher = watchMuseReply(stuck, "ses_transport", undefined, { closeTimeoutMs: 50 })
  watcher.expect("queue-1")
  const started = Date.now()
  await watcher.close()
  const elapsed = Date.now() - started
  assert.equal(abortSeen, true)
  assert.ok(elapsed >= 40 && elapsed < 2000, `close dauerte ${elapsed} ms`)
})

test("watchMuseReply close survives cleanup errors", async () => {
  const failing = () => ({
    [Symbol.asyncIterator]() {
      return {
        next: () => new Promise(() => {}),
        return: () => Promise.reject(new Error("cleanup kaputt")),
      }
    },
  })
  const watcher = watchMuseReply(failing, "ses_transport", undefined, { closeTimeoutMs: 50 })
  watcher.expect("queue-1")
  // Darf nicht werfen und nicht haengen, obwohl return() ablehnt und
  // next() nie zurueckkehrt.
  const started = Date.now()
  await watcher.close()
  assert.ok(Date.now() - started < 2000)
})

test("watchMuseReply close is idempotent and fast on a healthy stream", async () => {
  const control = controlledInbox()
  const watcher = watchMuseReply(control.subscribe, "ses_transport", undefined, {
    closeTimeoutMs: 5000,
  })
  watcher.expect("queue-1")
  const started = Date.now()
  await watcher.close()
  await watcher.close()
  assert.ok(Date.now() - started < 1000, "gesunder Stream darf nicht auf den Timeout warten")
  assert.equal(control.pending, false)
})
