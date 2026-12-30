import assert from "node:assert/strict"
import { createServer } from "node:http"
import test from "node:test"
import { delegateToMuse, idempotencyKey, signRequest } from "./bridge.ts"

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
    assert.notEqual(requests[0].headers["x-nonce"], requests[1].headers["x-nonce"])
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
