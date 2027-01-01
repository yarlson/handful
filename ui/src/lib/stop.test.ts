import { assert, test } from "vitest"
import { sendStop } from "./stop.ts"

test("a stop that fails says what did not stop and why", async () => {
  const errors: string[] = []
  await sendStop(
    () => Promise.reject(new Error("the server is gone")),
    "the turn",
    (text) => errors.push(text),
  )
  assert.deepEqual(errors, ["Could not stop the turn: the server is gone"])
})

test("a stop that finds the work ended already is no error", async () => {
  const errors: string[] = []
  await sendStop(
    () => Promise.resolve({ stopped: false }),
    "the turn",
    (text) => errors.push(text),
  )
  assert.deepEqual(errors, [])
})
