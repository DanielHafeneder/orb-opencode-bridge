// Shared synthetic inbox event fixture for the Muse plugin tests.
export function syntheticEvent(sessionID, queueID, text, metadata = {}) {
  return {
    type: "session.inbox.enqueued",
    data: {
      sessionID,
      inboxID: `msg_${queueID}`,
      item: {
        type: "synthetic",
        payload: {
          text: `<background-result kind="muse" queue="${queueID}" state="completed">\n${text}\n</background-result>`,
          description: `Muse reply (queue ID ${queueID})`,
          metadata: { source: "muse", queueID, ...metadata },
        },
      },
    },
  }
}
