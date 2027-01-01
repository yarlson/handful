// sendStop sends a stop and gives onError the text of a failure. An answer of stopped: false is
// none: the work ended before the stop came.
export async function sendStop(
  send: () => Promise<{ stopped: boolean }>,
  what: string,
  onError: (text: string) => void,
): Promise<void> {
  try {
    await send()
  } catch (e) {
    onError(`Could not stop ${what}: ${(e as Error).message}`)
  }
}
