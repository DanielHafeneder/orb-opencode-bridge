import { createHash, createHmac, randomBytes } from "node:crypto"
import { readFileSync } from "node:fs"

export const DEFAULT_BRIDGE_URL = "http://127.0.0.1:8787"
export const DEFAULT_SECRET_ENV = "ORB_OPENCODE_HMAC_SECRET"
export const LEGACY_SECRET_ENV = "BRIDGE_OPENCODE_HMAC_SECRET"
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
  /** Legt die erwartete Queue-ID fest; frueher eingetroffene Antworten werden gepuffert. */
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

// watchMuseReply startet die Event-Subscription bevor die Aufgabe an die
// Bridge geht, damit auch eine sehr schnelle Antwort nicht verloren geht.
// Korreliert wird ueber die eindeutige Transport-Session, die
// orb-muse-Metadaten und die Queue-ID; die Subscription wird bei
// Antwort/Abort geschlossen.
export interface WatchOptions {
  /** Obergrenze fuer den Teardown in close(); Standard 2000 ms. */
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
  // Eine spaetere wait()-Registrierung darf keinen unhandled rejection ausloesen.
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
    fail(new Error("Muse-Antwort abgebrochen"))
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
          if (!metadata || metadata.source !== "orb-muse") continue
          const queueID = typeof metadata.queueID === "string" ? metadata.queueID : ""
          const text = payload?.text
          if (!queueID || typeof text !== "string" || !text) continue
          if (expectedQueueID !== undefined) {
            if (queueID === expectedQueueID) settle(unwrapMuseReply(text, queueID))
            continue
          }
          // Antwort kann eintreffen, bevor delegateToMuse die Queue-ID
          // zurueckgeliefert hat. Dann bis expect() puffern.
          if (!buffered.has(queueID)) buffered.set(queueID, unwrapMuseReply(text, queueID))
        }
        if (!settled) {
          const error = new Error(
            controller.signal.aborted
              ? "Muse-Antwort abgebrochen"
              : "Muse-Antwort-Stream beendet, ohne Antwort zu liefern",
          )
          // Eine gepufferte Antwort kann noch zur erwarteten Queue-ID passen.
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
        fail(new Error("Muse-Queue-ID fehlt"))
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
      if (!settled && expectedQueueID === undefined) fail(new Error("Muse-Queue-ID wurde nicht gesetzt"))
      return reply
    },
    // Begrenzter Teardown: Abort ausloesen, dem Stream per
    // iterator.return() die Chance zum Aufraeumen geben, aber nie
    // laenger als closeTimeoutMs warten. Ein Stream, der das
    // Abort-Signal ignoriert oder dessen next()/return() nie
    // zurueckkehrt, darf close() (und damit den Tool-Call und das
    // Session-Cleanup in index.ts) nicht blockieren. Der
    // Hintergrund-Task ist dann abort-signalisiert und seine
    // Promise mit einem Catch versehen, sodass weder ein
    // unhandled rejection noch ein unkontrollierter Task bleibt.
    // Cleanup-Fehler werden bewusst nicht geworfen, damit sie ein
    // bereits vorliegendes Ergebnis nicht maskieren.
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
  const raw = stringOption(options.bridgeURL) || stringOption(env.ORB_BRIDGE_URL) || DEFAULT_BRIDGE_URL
  let url: URL
  try {
    url = new URL(raw)
  } catch {
    throw new Error("Orb-Bridge-URL ist ungueltig (bridgeURL / ORB_BRIDGE_URL)")
  }
  if (url.protocol !== "http:" && url.protocol !== "https:") {
    throw new Error("Orb-Bridge-URL muss http:// oder https:// nutzen")
  }
  if (url.username || url.password) {
    throw new Error("Orb-Bridge-URL darf keine Zugangsdaten enthalten")
  }
  if (url.pathname !== "/" || url.search || url.hash) {
    throw new Error("Orb-Bridge-URL darf keinen Pfad, Query oder Hash enthalten")
  }
  return url.origin
}

export function readSecret(options: PluginOptions, env: Env = process.env): string {
  const secretFile = stringOption(options.secretFile) || stringOption(env.ORB_OPENCODE_SECRET_FILE)
  if (secretFile) {
    try {
      const value = readFileSync(secretFile, "utf8").trim()
      if (value) return value
      throw new Error("leer")
    } catch {
      throw new Error("Orb-Bridge-Secret konnte nicht aus secretFile / ORB_OPENCODE_SECRET_FILE gelesen werden")
    }
  }
  const configuredEnv = stringOption(options.secretEnv)
  const candidates = configuredEnv
    ? [configuredEnv, DEFAULT_SECRET_ENV, LEGACY_SECRET_ENV]
    : [DEFAULT_SECRET_ENV, LEGACY_SECRET_ENV]
  for (const name of candidates) {
    const value = stringOption(env[name])
    if (value) return value
  }
  const name = configuredEnv || DEFAULT_SECRET_ENV
  throw new Error(
    `Orb-Bridge-Secret fehlt (secretFile / ORB_OPENCODE_SECRET_FILE oder Umgebungsvariable ${name})`,
  )
}

export function idempotencyKey(sessionID: string, messageID: string, callID: string): string {
  const digest = createHash("sha256")
    .update(`orb-muse\n${sessionID}\n${messageID}\n${callID}`)
    .digest("hex")
  return `muse:${digest}`
}

export function transportSessionID(sessionID: string, messageID: string, callID: string): string {
  const digest = createHash("sha256")
    .update(`orb-muse-transport\n${sessionID}\n${messageID}\n${callID}`)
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
  return new Error("Orb-Bridge-Anfrage abgebrochen oder Timeout")
}

export async function delegateToMuse(input: DelegateInput): Promise<DelegateResult> {
  const task = input.task
  if (typeof task !== "string" || !task.trim()) {
    throw new Error("muse_delegate: task darf nicht leer sein")
  }
  if (new TextEncoder().encode(task).byteLength > MAX_TASK_BYTES) {
    throw new Error(`muse_delegate: task ist zu lang (max ${MAX_TASK_BYTES} Bytes)`)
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
          throw new Error("Orb-Bridge antwortete mit ungueltigem JSON")
        }
        if (typeof parsed.queued !== "string" || !parsed.queued) {
          throw new Error("Orb-Bridge-Antwort enthaelt keine Queue-ID")
        }
        return { queued: parsed.queued, duplicate: parsed.duplicate === true }
      }
      const detail = await errorDetail(response)
      const error = new Error(`Orb-Bridge lehnte Delegation ab (HTTP ${response.status})${detail}`)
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
      ? lastError.message.startsWith("Orb-Bridge lehnte Delegation ab")
        ? lastError.message
        : lastError.name === "AbortError"
          ? "Timeout"
          : lastError.message
      : "Netzwerkfehler"
  throw new Error(`Orb-Bridge nicht erreichbar (${input.bridgeURL}): ${reason}`)
}
