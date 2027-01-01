import { renderToStaticMarkup } from "react-dom/server"
import { assert, test } from "vitest"
import { FALLBACK_ALIASES, ModelChip, ModelEffortFields } from "./model.tsx"

const none = { value: "", source: "claude-code" as const }

test("a chip is a labelled button, attention-coloured with a warning icon on a mismatch", () => {
  const ok = renderToStaticMarkup(
    <ModelChip
      effective={{ model: "opus", modelSource: "bot", effort: "max", effortSource: "bot" }}
      aliases={FALLBACK_ALIASES}
      onClick={() => {}}
    />,
  )
  assert.include(ok, "<button")
  assert.include(ok, 'aria-label="Model Opus, set on this bot. Requested effort max, set on this bot. Open settings."')
  assert.include(ok, "Opus · max")
  assert.notInclude(ok, "attention")
  const bad = renderToStaticMarkup(
    <ModelChip
      effective={{
        model: "opus",
        modelSource: "bot",
        modelId: "claude-sonnet-5-5",
        modelMismatch: true,
        effort: "",
        effortSource: "claude-code",
      }}
      aliases={FALLBACK_ALIASES}
    />,
  )
  assert.include(bad, "attention")
  assert.include(bad, "<svg")
  assert.include(bad, 'aria-label="Asked for Opus, ran claude-sonnet-5-5.')
})

test("a team chip says when members override the team's model", () => {
  const html = renderToStaticMarkup(
    <ModelChip
      effective={{ model: "sonnet", modelSource: "team", effort: "medium", effortSource: "team" }}
      aliases={FALLBACK_ALIASES}
      prefix="Team: "
      suffix="· mixed"
      action="Open members."
      onClick={() => {}}
    />,
  )
  assert.include(html, "Team: ")
  assert.include(html, "Sonnet · medium")
  assert.include(html, "· mixed")
  assert.include(html, "Open members.")
})

test("the fields are labelled selects that show what they inherit by default", () => {
  const html = renderToStaticMarkup(
    <ModelEffortFields
      id="bot"
      model=""
      effort=""
      onModel={() => {}}
      onEffort={() => {}}
      inherited={{ model: { value: "sonnet", source: "config" }, effort: none }}
      defaults={null}
    />,
  )
  assert.include(html, '<label data-slot="label" class')
  assert.match(html, /for="bot-model"/)
  assert.match(html, /<button[^>]*role="combobox"[^>]*id="bot-model"/)
  assert.match(html, /for="bot-effort"/)
  assert.match(html, /<button[^>]*role="combobox"[^>]*id="bot-effort"/)
  assert.include(html, ">Default — Sonnet (from config)</span>")
  assert.include(html, ">Default (model&#x27;s own)</span>")
  assert.notInclude(html, "nearest lower")
})

test("a custom model shows its labelled field, and an error is tied to it", () => {
  const html = renderToStaticMarkup(
    <ModelEffortFields
      id="bot"
      model="claude opus"
      effort="max"
      onModel={() => {}}
      onEffort={() => {}}
      inherited={{ model: none, effort: none }}
      defaults={null}
      invalid="A model ID can't contain spaces or start with '-'."
    />,
  )
  assert.match(html, /for="bot-model-custom"/)
  assert.include(html, 'aria-invalid="true"')
  assert.include(html, 'aria-describedby="bot-model-error"')
  assert.include(html, 'id="bot-model-error"')
  assert.include(html, ">Custom model ID…</span>")
  assert.include(html, ">Max</span>")
  assert.include(html, "nearest lower")
})

test("a member's chip names the member in its label only", () => {
  const html = renderToStaticMarkup(
    <ModelChip
      effective={{ model: "haiku", modelSource: "bot", effort: "low", effortSource: "team" }}
      aliases={FALLBACK_ALIASES}
      who="Triage"
    />,
  )
  assert.include(
    html,
    'aria-label="Triage: Model Haiku, set on this bot. Requested effort low, the team&#x27;s default."',
  )
  assert.notInclude(html, ">Triage")
})

test("a saved model is a preset only on the engine that offers it", () => {
  for (const [engine, model, label] of [
    ["codex", "gpt-6.3-astra", "GPT-6.3 Astra"],
    ["codex", "gpt-6.2-astra", "GPT-6.2 Astra"],
    ["codex", "gpt-6.2-sol", "GPT-6.2 Sol"],
    ["codex", "gpt-6.1-terra", "GPT-6.1 Terra"],
    ["codex", "gpt-6.1-sol", "GPT-6.1 Sol"],
    ["codex", "gpt-6-astra", "GPT-6 Astra"],
    ["codex", "gpt-6-sol", "GPT-6 Sol"],
    ["codex", "gpt-6-luna", "GPT-6 Luna"],
    ["codex", "gpt-5.6-luna", "GPT-5.6 Luna"],
    ["antigravity", "gemini-4-neon", "Gemini Neon"],
    ["antigravity", "gemini-4-carbon", "Gemini Carbon"],
    ["antigravity", "gemini-helium", "Gemini Helium"],
    ["antigravity", "gemini-4-hydrogen", "Gemini Hydrogen"],
    ["antigravity", "gemini-pro-orchestrator-neon", "Orchestrator (Neon)"],
    ["antigravity", "gemini-pro-orchestrator", "Orchestrator (Carbon)"],
    ["antigravity", "claude-opus-5-5", "Claude Opus 5.5"],
    ["antigravity", "claude-sonnet-5-5", "Claude Sonnet 5.5"],
    ["codex", "gemini-4-neon", "Custom model ID…"],
    ["antigravity", "gpt-6.3-astra", "Custom model ID…"],
    ["claude", "claude-opus-5-5", "Custom model ID…"],
  ] as const) {
    const html = renderToStaticMarkup(
      <ModelEffortFields
        id="bot"
        engine={engine}
        model={model}
        effort=""
        onModel={() => {}}
        onEffort={() => {}}
        inherited={{ model: none, effort: none }}
        defaults={null}
      />,
    )
    assert.include(html, `>${label}</span>`, `${engine} model ${model}`)
  }
})

test("a bot on Codex or Antigravity picks its engine's default or a custom ID, with no Claude value", () => {
  for (const [engine, name, example] of [
    ["codex", "Codex", "gpt-6.3-astra"],
    ["antigravity", "Antigravity", "gemini-4-hydrogen"],
  ] as const) {
    const fields = (model: string, effort: string) =>
      renderToStaticMarkup(
        <ModelEffortFields
          id="bot"
          engine={engine}
          model={model}
          effort={effort}
          onModel={() => {}}
          onEffort={() => {}}
          inherited={{ model: { value: "sonnet", source: "config" }, effort: { value: "high", source: "flag" } }}
          defaults={null}
        />,
      )
    const unset = fields("", "")
    assert.equal(unset.split(`>${name} default</span>`).length - 1, 2)
    assert.include(unset, ">Not every model has every level.</p>")
    assert.notMatch(unset, /Sonnet|High|Claude|Change the defaults/)
    // An alias is a Claude model, so here it is only a custom ID.
    const custom = fields("opus", "max")
    assert.include(custom, ">Custom model ID…</span>")
    assert.include(custom, `placeholder="${example}"`)
    assert.notInclude(custom, "nearest lower")
  }
})

test("a chip names the engine whose default applies", () => {
  const html = renderToStaticMarkup(
    <ModelChip
      effective={{ model: "", modelSource: "claude-code", effort: "", effortSource: "claude-code" }}
      engine="codex"
      aliases={FALLBACK_ALIASES}
    />,
  )
  assert.include(html, 'aria-label="Model Codex default, from Codex. Effort: Codex default."')
})
