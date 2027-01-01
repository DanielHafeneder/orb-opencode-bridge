import { createHash, createHmac, randomBytes } from "node:crypto"
import { readFileSync } from "node:fs"

export const DEFAULT_BRIDGE_URL = "http://127.0.0.1:8787"
export const DEFAULT_SECRET_ENV = "BRIDGE_OPENCODE_HMAC_SECRET"
export const MAX_TASK_BYTES = 100000

const REQUEST_TIMEOUT_MS = 5000
const ATTEMPTS = 2

export type PluginOptions = Readonly<Record<string, unknown>>
export type Env = Readonly<Record<string, string | undefined>>

export interface DelegateInput {
  readonly bridgeURL: string
  readonly secret: string
  readonly sessionID: string
  readonly messageID: string
  readonly callID: string
  readonly task: string
  readonly replyResume?: boolean
  readonly signal?: AbortSignal
  readonly fetchImpl?: typeof fetch
  readonly timeoutMs?: number
}

export interface DelegateResult {
  readonly queued: string
  readonly duplicate: boolean
}

export interface MuseSyntheticInboxEvent {
  readonly type: string
  readonly data?: {
    readonly sessionID?: string
    readonly inboxID?: string
    readonly item?: {
      readonly type?: string
      readonly payload?: {
        readonly text?: string
        readonly description?: string
        readonly metadata?: Readonly<Record<string, unknown>>
      }
    }
  }
}

export interface MuseReplyWatcher {
  /** Sets the expected queue ID; replies that arrived earlier are buffered. */
  readonly expect: (queueID: string) => void
  readonly wait: () => Promise<string>
  readonly close: () => Promise<void>
}

export function unwrapMuseReply(text: string, queueID: string): string {
  const prefix = `<background-result kind="muse" queue="${queueID}" state="completed">\n`
  const suffix = "\n</background-result>"
  if (text.startsWith(prefix) && text.endsWith(suffix)) {
    return text.slice(prefix.length, text.length - suffix.length)
  }
  return text
}

// watchMuseReply starts the event subscription before the task goes to
// the bridge, so even a very fast reply is not lost. Correlation uses
// the unique transport session, the muse metadata and the queue ID;
// the subscription is closed on reply or abort.
export interface WatchOptions {
  /** Upper bound for the teardown in close(); default 2000 ms. */
  readonly closeTimeoutMs?: number
}

export const DEFAULT_CLOSE_TIMEOUT_MS = 2000

export function watchMuseReply(
  subscribe: (signal: AbortSignal) => AsyncIterable<MuseSyntheticInboxEvent>,
  sessionID: string,
  signal?: AbortSignal,
  options: WatchOptions = {},
): MuseReplyWatcher {
  const closeTimeoutMs =
    options.closeTimeoutMs !== undefined &&
    Number.isFinite(options.closeTimeoutMs) &&
    options.closeTimeoutMs >= 0
      ? options.closeTimeoutMs
      : DEFAULT_CLOSE_TIMEOUT_MS
  const controller = new AbortController()
  let settled = false
  let expectedQueueID: string | undefined
  let streamError: Error | undefined
  const buffered = new Map<string, string>()
  let resolveReply: (text: string) => void = () => {}
  let rejectReply: (error: Error) => void = () => {}
  const reply = new Promise<string>((resolve, reject) => {
    resolveReply = resolve
    rejectReply = reject
  })
  // A later wait() registration must not cause an unhandled rejection.
  void reply.catch(() => {})

  const settle = (text: string) => {
    if (settled) return
    settled = true
    resolveReply(text)
  }
  const fail = (error: Error) => {
    if (settled) return
    settled = true
    rejectReply(error)
  }
  const abort = () => {
    controller.abort()
    fail(new Error("Muse reply aborted"))
  }
  const onAbort = () => abort()
  if (signal?.aborted) abort()
  else signal?.addEventListener("abort", onAbort, { once: true })

  let iterator: AsyncIterator<MuseSyntheticInboxEvent> | undefined
  let done: Promise<void> = Promise.resolve()
  if (!signal?.aborted) {
    done = (async () => {
      try {
        iterator = subscribe(controller.signal)[Symbol.asyncIterator]()
        for (;;) {
          const next = await iterator.next()
          if (next.done) break
          const event = next.value
          if (settled) break
          if (event?.type !== "session.inbox.enqueued") continue
          const data = event.data
          if (!data || data.sessionID !== sessionID) continue
          const item = data.item
          if (item?.type !== "synthetic") continue
          const payload = item.payload
          const metadata = payload?.metadata
          if (!metadata || metadata.source !== "muse") continue
          const queueID = typeof metadata.queueID === "string" ? metadata.queueID : ""
          const text = payload?.text
          if (!queueID || typeof text !== "string" || !text) continue
          if (expectedQueueID !== undefined) {
            if (queueID === expectedQueueID) settle(unwrapMuseReply(text, queueID))
            continue
          }
          // A reply can arrive before delegateToMuse has returned the
          // queue ID. Buffer it until expect() in that case.
          if (!buffered.has(queueID)) buffered.set(queueID, unwrapMuseReply(text, queueID))
        }
        if (!settled) {
          const error = new Error(
            controller.signal.aborted
              ? "Muse reply aborted"
              : "Muse reply stream ended without delivering a reply",
          )
          // A buffered reply may still match the expected queue ID.
          if (expectedQueueID === undefined && buffered.size > 0) streamError = error
          else fail(error)
        }
      } catch (error) {
        const failure = error instanceof Error ? error : new Error(String(error))
        if (expectedQueueID === undefined && buffered.size > 0) streamError = failure
        else fail(failure)
      }
    })()
  }

  return {
    expect: (queueID: string) => {
      if (settled || expectedQueueID !== undefined) return
      if (!queueID) {
        fail(new Error("Muse queue ID missing"))
        return
      }
      expectedQueueID = queueID
      const candidate = buffered.get(queueID)
      buffered.clear()
      if (candidate !== undefined) settle(candidate)
      else if (streamError) fail(streamError)
    },
    wait: () => {
      if (signal?.aborted && !settled) abort()
      if (!settled && expectedQueueID === undefined) fail(new Error("Muse queue ID was not set"))
      return reply
    },
    // Bounded teardown: trigger abort, give the stream a chance to
    // clean up via iterator.return(), but never wait longer than
    // closeTimeoutMs. A stream that ignores the abort signal or whose
    // next()/return() never returns must not block close() (and with
    // it the tool call and the session cleanup in index.ts). The
    // background task is then abort-signalled and its promise has a
    // catch attached, so neither an unhandled rejection nor an
    // uncontrolled task remains. Cleanup errors are deliberately not
    // thrown, so they cannot mask an existing result.
    close: async () => {
      controller.abort()
      signal?.removeEventListener("abort", onAbort)
      const cleanup = (async () => {
        try {
          await iterator?.return?.()
        } catch {}
        await done.catch(() => {})
      })()
      void cleanup.catch(() => {})
      let timer: ReturnType<typeof setTimeout> | undefined
      try {
        await Promise.race([
          cleanup,
          new Promise<void>((resolve) => {
            timer = setTimeout(resolve, closeTimeoutMs)
          }),
        ])
      } finally {
        if (timer !== undefined) clearTimeout(timer)
      }
    },
  }
}

function stringOption(value: unknown): string {
  return typeof value === "string" ? value.trim() : ""
}

export function resolveBridgeURL(options: PluginOptions, env: Env = process.env): string {
  const raw = stringOption(options.bridgeURL) || stringOption(env.MUSE_BRIDGE_URL) || DEFAULT_BRIDGE_URL
  let url: URL
  try {
    url = new URL(raw)
  } catch {
    throw new Error("Muse bridge URL is invalid (bridgeURL / MUSE_BRIDGE_URL)")
  }
  if (url.protocol !== "http:" && url.protocol !== "https:") {
    throw new Error("Muse bridge URL must use http:// or https://")
  }
  if (url.username || url.password) {
    throw new Error("Muse bridge URL must not contain credentials")
  }
  if (url.pathname !== "/" || url.search || url.hash) {
    throw new Error("Muse bridge URL must not contain a path, query, or hash")
  }
  return url.origin
}

export function readSecret(options: PluginOptions, env: Env = process.env): string {
  const secretFile = stringOption(options.secretFile) || stringOption(env.MUSE_OPENCODE_SECRET_FILE)
  if (secretFile) {
    try {
      const value = readFileSync(secretFile, "utf8").trim()
      if (value) return value
      throw new Error("empty")
    } catch {
      throw new Error("Muse bridge secret could not be read from secretFile / MUSE_OPENCODE_SECRET_FILE")
    }
  }
  const configuredEnv = stringOption(options.secretEnv)
  const candidates = configuredEnv ? [configuredEnv, DEFAULT_SECRET_ENV] : [DEFAULT_SECRET_ENV]
  for (const name of candidates) {
    const value = stringOption(env[name])
    if (value) return value
  }
  const name = configuredEnv || DEFAULT_SECRET_ENV
  throw new Error(
    `Muse bridge secret is missing (secretFile / MUSE_OPENCODE_SECRET_FILE or environment variable ${name})`,
  )
}

export function idempotencyKey(sessionID: string, messageID: string, callID: string): string {
  const digest = createHash("sha256")
    .update(`muse\n${sessionID}\n${messageID}\n${callID}`)
    .digest("hex")
  return `muse:${digest}`
}

export function transportSessionID(sessionID: string, messageID: string, callID: string): string {
  const digest = createHash("sha256")
    .update(`muse-transport\n${sessionID}\n${messageID}\n${callID}`)
    .digest("hex")
    .slice(0, 32)
  return `ses_muse_${digest}`
}

export function signRequest(
  secret: string,
  method: string,
  target: string,
  timestamp: number,
  nonce: string,
  body: string,
): string {
  const mac = createHmac("sha256", secret)
  mac.update(`v2\n${method}\n${target}\n${timestamp}\n${nonce}\n`)
  mac.update(body)
  return `sha256=${mac.digest("hex")}`
}

async function errorDetail(response: Response): Promise<string> {
  try {
    const raw = await response.text()
    if (!raw) return ""
    const parsed = JSON.parse(raw) as { error?: unknown }
    if (typeof parsed.error === "string" && parsed.error.trim()) return `: ${parsed.error.trim()}`
  } catch {}
  return ""
}

function abortError(): Error {
  return new Error("Muse bridge request aborted or timed out")
}

export async function delegateToMuse(input: DelegateInput): Promise<DelegateResult> {
  const task = input.task
  if (typeof task !== "string" || !task.trim()) {
    throw new Error("muse_delegate: task must not be empty")
  }
  if (new TextEncoder().encode(task).byteLength > MAX_TASK_BYTES) {
    throw new Error(`muse_delegate: task is too long (max ${MAX_TASK_BYTES} bytes)`)
  }

  const target = `${input.bridgeURL}/webhook/opencode`
  const body = JSON.stringify({
    kind: "result",
    text: task,
    session_id: input.sessionID,
    idempotency_key: idempotencyKey(input.sessionID, input.messageID, input.callID),
    ...(input.replyResume === undefined ? {} : { reply_resume: input.replyResume }),
  })
  const timeoutMs = input.timeoutMs ?? REQUEST_TIMEOUT_MS
  const fetchImpl = input.fetchImpl ?? fetch
  let lastError: unknown

  for (let attempt = 1; attempt <= ATTEMPTS; attempt++) {
    if (input.signal?.aborted) throw abortError()
    const timestamp = Math.floor(Date.now() / 1000)
    const nonce = randomBytes(16).toString("hex")
    const signature = signRequest(input.secret, "POST", "/webhook/opencode", timestamp, nonce, body)
    const controller = new AbortController()
    const timer = setTimeout(() => controller.abort(), timeoutMs)
    const onAbort = () => controller.abort()
    input.signal?.addEventListener("abort", onAbort, { once: true })
    let retryable = true
    try {
      const response = await fetchImpl(target, {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "X-Timestamp": String(timestamp),
          "X-Nonce": nonce,
          "X-Signature": signature,
        },
        body,
        redirect: "error",
        signal: controller.signal,
      })
      if (response.ok) {
        let parsed: { queued?: unknown; duplicate?: unknown }
        try {
          parsed = (await response.json()) as { queued?: unknown; duplicate?: unknown }
        } catch {
          throw new Error("Muse bridge responded with invalid JSON")
        }
        if (typeof parsed.queued !== "string" || !parsed.queued) {
          throw new Error("Muse bridge response contains no queue ID")
        }
        return { queued: parsed.queued, duplicate: parsed.duplicate === true }
      }
      const detail = await errorDetail(response)
      const error = new Error(`Muse bridge rejected the delegation (HTTP ${response.status})${detail}`)
      if (response.status < 500 && response.status !== 408 && response.status !== 429) {
        retryable = false
        throw error
      }
      lastError = error
    } catch (error) {
      if (input.signal?.aborted) throw abortError()
      if (!retryable) throw error
      lastError = error
    } finally {
      clearTimeout(timer)
      input.signal?.removeEventListener("abort", onAbort)
    }
    if (attempt < ATTEMPTS) {
      await new Promise<void>((resolve, reject) => {
        const onAbort = () => {
          clearTimeout(delay)
          reject(abortError())
        }
        const delay = setTimeout(() => {
          input.signal?.removeEventListener("abort", onAbort)
          resolve()
        }, 250)
        input.signal?.addEventListener("abort", onAbort, { once: true })
      })
    }
  }

  const reason =
    lastError instanceof Error
      ? lastError.message.startsWith("Muse bridge rejected the delegation")
        ? lastError.message
        : lastError.name === "AbortError"
          ? "Timeout"
          : lastError.message
      : "network error"
  throw new Error(`Muse bridge unreachable (${input.bridgeURL}): ${reason}`)
}
