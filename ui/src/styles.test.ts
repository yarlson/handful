import { readdirSync, readFileSync } from "node:fs"
import { join, relative } from "node:path"
import { assert, test } from "vitest"

const root = import.meta.dirname
const css = readFileSync(join(root, "index.css"), "utf8")

// State colours come from the attention, info and success tokens; bot colours are the one palette.
const RAW_COLOUR = /\b(?:amber|blue|emerald)-\d{2,3}\b/
const EXEMPT = new Set(["lib/bot-color.ts"])
const PIXEL_TEXT = /\btext-\[\d+(?:\.\d+)?px\]/
// Every control has the 3px ring of the shadcn Button. A bare ring or outline (1px), a 1, 2, 4 or
// 8px one, or an arbitrary width is a second style.
const OTHER_FOCUS_RING =
  /\b(?:focus|focus-visible|focus-within):(?:(?:ring|outline)-(?:[1248]\b|\[[^\]]*\])|(?:ring|outline)(?![\w/-]))/

function sources(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const path = join(dir, e.name)
    if (e.isDirectory()) return sources(path)
    return /\.tsx?$/.test(e.name) && !/\.test\.tsx?$/.test(e.name) ? [path] : []
  })
}

function hits(pattern: RegExp, path: string, text: string): string[] {
  return text.split("\n").flatMap((line, i) => (pattern.test(line) ? [`${path}:${i + 1}: ${line.trim()}`] : []))
}

function sourceHits(pattern: RegExp): string[] {
  return sources(root)
    .map((path) => relative(root, path))
    .filter((path) => !EXEMPT.has(path))
    .flatMap((path) => hits(pattern, path, readFileSync(join(root, path), "utf8")))
}

function block(selector: string): string {
  const start = css.indexOf(selector)
  assert.notEqual(start, -1, `index.css has no ${selector}`)
  let depth = 0
  for (let i = css.indexOf("{", start); i < css.length; i++) {
    if (css[i] === "{") depth++
    if (css[i] === "}" && --depth === 0) return css.slice(start, i + 1)
  }
  throw new Error(`index.css: ${selector} is not closed`)
}

test("the scan finds a raw amber, blue or emerald class and passes the state tokens", () => {
  assert.deepEqual(hits(RAW_COLOUR, "x.tsx", 'a\n<span className="text-amber-700 dark:bg-emerald-400/10" />\nb'), [
    'x.tsx:2: <span className="text-amber-700 dark:bg-emerald-400/10" />',
  ])
  assert.deepEqual(hits(RAW_COLOUR, "x.tsx", 'className="border-blue-600"'), ['x.tsx:1: className="border-blue-600"'])
  assert.deepEqual(hits(RAW_COLOUR, "x.tsx", 'className="bg-attention-surface text-info-foreground bg-success/10"'), [])
})

test("no component uses a raw amber, blue or emerald colour class", () => {
  assert.deepEqual(sourceHits(RAW_COLOUR), [])
})

test("the scan finds a pixel text size and passes the type scale", () => {
  assert.deepEqual(hits(PIXEL_TEXT, "x.tsx", '<p className="text-muted-foreground text-[13px]">'), [
    'x.tsx:1: <p className="text-muted-foreground text-[13px]">',
  ])
  assert.deepEqual(hits(PIXEL_TEXT, "x.tsx", 'className="text-xs text-[0.85em] text-[var(--x)]"'), [])
})

test("no component sets its text size in pixels", () => {
  assert.deepEqual(sourceHits(PIXEL_TEXT), [])
})

test("reduced motion stops every animation and transition", () => {
  const reduced = block("@media (prefers-reduced-motion: reduce)")
  assert.match(reduced, /\*,\s*::before,\s*::after\s*\{/)
  assert.match(reduced, /animation:\s*none\s*!important/)
  assert.match(reduced, /transition-duration:\s*0ms\s*!important/)
})

test("transitions take the base duration token by default", () => {
  assert.match(block("@theme inline"), /--default-transition-duration:\s*var\(--duration-base\)/)
  const light = block(":root {")
  assert.match(light, /--duration-fast:\s*100ms/)
  assert.match(light, /--duration-base:\s*150ms/)
})

test("every control without its own ring shows the 3px focus ring of the shadcn Button", () => {
  const base = block("@layer base")
  assert.match(
    base,
    /:focus-visible\s*\{\s*outline:\s*3px solid color-mix\(in oklab, var\(--ring\) 50%, transparent\);\s*outline-offset:\s*0;/,
  )
})

test("the scan finds a focus ring of another width and passes the 3px ring", () => {
  for (const ring of [
    "focus-visible:ring-2",
    "focus:outline-1",
    "focus-visible:ring",
    "focus-visible:outline",
    "focus-visible:ring-[2px]",
    "focus-within:outline-[3px]",
  ]) {
    assert.deepEqual(hits(OTHER_FOCUS_RING, "x.tsx", `className="a ${ring} b"`), [`x.tsx:1: className="a ${ring} b"`])
  }
  assert.deepEqual(
    hits(
      OTHER_FOCUS_RING,
      "x.tsx",
      'className="focus-visible:ring-3 focus-visible:ring-ring/50 focus-visible:ring-0 focus-visible:outline-none focus-visible:ring-destructive/20"',
    ),
    [],
  )
})

test("no control sets a focus ring of another width", () => {
  assert.deepEqual(sourceHits(OTHER_FOCUS_RING), [])
})

type Color = [number, number, number]

// srgb is an oklch colour in sRGB, from the matrices of CSS Color 4.
function srgb([l, c, h]: Color): Color {
  const a = c * Math.cos((h * Math.PI) / 180)
  const b = c * Math.sin((h * Math.PI) / 180)
  const L = (l + 0.3963377774 * a + 0.2158037573 * b) ** 3
  const M = (l - 0.1055613458 * a - 0.0638541728 * b) ** 3
  const S = (l - 0.0894841775 * a - 1.291485548 * b) ** 3
  const gamma = (v: number) => {
    const clipped = Math.min(1, Math.max(0, v))
    return clipped <= 0.0031308 ? 12.92 * clipped : 1.055 * clipped ** (1 / 2.4) - 0.055
  }
  return [
    gamma(4.0767416621 * L - 3.3077115913 * M + 0.2309699292 * S),
    gamma(-1.2684380046 * L + 2.6097574011 * M - 0.3413193965 * S),
    gamma(-0.0041960863 * L - 0.7034186147 * M + 1.707614701 * S),
  ]
}

// contrast is the WCAG 2 contrast ratio of two sRGB colours.
function contrast(x: Color, y: Color): number {
  const luminance = (color: Color) => {
    const [r, g, b] = color.map((v) => (v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4))
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  const [dark, light] = [luminance(x), luminance(y)].toSorted((a, b) => a - b)
  return (light + 0.05) / (dark + 0.05)
}

test("the contrast of white on black is 21, and of a known grey on white 4.54", () => {
  assert.closeTo(contrast(srgb([1, 0, 0]), srgb([0, 0, 0])), 21, 0.01)
  assert.closeTo(contrast([118 / 255, 118 / 255, 118 / 255], [1, 1, 1]), 4.54, 0.01)
})

test.each([":root {", ".dark {"])("each code colour is at least 4.5:1 on each background of a diff in %s", (theme) => {
  const tokens = new Map<string, string>()
  for (const selector of [":root {", theme])
    for (const [, name, value] of block(selector).matchAll(/--([\w-]+):\s*([^;]+);/g)) tokens.set(name, value)
  const color = (name: string): Color => {
    const value = tokens.get(name) ?? ""
    const alias = /^var\(--([\w-]+)\)$/.exec(value)
    if (alias) return color(alias[1])
    const parts = /^oklch\(([\d.]+) ([\d.]+) ([\d.]+)\)$/.exec(value)
    assert.isNotNull(parts, `--${name}: ${value} is not an opaque oklch colour`)
    return srgb([Number(parts![1]), Number(parts![2]), Number(parts![3])])
  }
  const used = [...css.matchAll(/\.hljs-[^{}]*\{[^}]*?color: var\(--([\w-]+)\)/g)].map((m) => m[1])
  assert.lengthOf(used, 10)
  const tint = (name: string) => color(name).map((v, i) => v * 0.1 + color("muted")[i] * 0.9) as Color
  const backgrounds = { added: tint("success"), removed: tint("destructive"), plain: color("muted") }
  const low = ["foreground", ...used].flatMap((name) =>
    Object.entries(backgrounds)
      .map(([line, background]) => ({ line, ratio: contrast(color(name), background) }))
      .filter(({ ratio }) => ratio < 4.5)
      .map(({ line, ratio }) => `${name} on ${line}: ${ratio.toFixed(2)}`),
  )
  assert.deepEqual(low, [])
})
