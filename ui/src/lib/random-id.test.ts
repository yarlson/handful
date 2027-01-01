import { afterEach, assert, test, vi } from "vitest"
import { randomId } from "./random-id.ts"

afterEach(() => vi.unstubAllGlobals())

// stubBytes makes a page outside a secure context, where crypto has no randomUUID, and whose
// random bytes are all byte.
function stubBytes(byte: number) {
  vi.stubGlobal("crypto", { getRandomValues: (bytes: Uint8Array) => bytes.fill(byte) })
}

test("outside a secure context an id is a version 4 UUID of the random bytes", () => {
  stubBytes(0)
  assert.equal(randomId(), "00000000-0000-4000-8000-000000000000")
  stubBytes(0xff)
  assert.equal(randomId(), "ffffffff-ffff-4fff-bfff-ffffffffffff")
})

test("two ids differ", () => {
  assert.notEqual(randomId(), randomId())
})
