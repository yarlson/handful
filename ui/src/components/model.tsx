import { useEffect, useState, type ReactNode } from "react"
import { AlertTriangle } from "lucide-react"
import { Tooltip } from "radix-ui"
import { api, type Engine } from "@/lib/api"
import { onClaudeCode } from "@/lib/engines"
import {
  chipLabel,
  chipText,
  CUSTOM,
  defaultEffortOption,
  defaultModelOption,
  effortName,
  modelName,
  selectValue,
  type Defaults,
  type Effective,
  type Inherited,
} from "@/lib/model"
import { Input } from "@/components/ui/input"
import { openSettingsPage } from "@/components/settings"
import { Label } from "@/components/ui/label"
import { OptionSelect } from "@/components/option-select"
import { cn } from "@/lib/utils"

// FALLBACK_ALIASES name models before GET /api/defaults has answered.
export const FALLBACK_ALIASES = ["fable", "opus", "sonnet", "haiku"]

// OPEN_SETTINGS is the event that asks the app to open a bot's settings at its model.
export const OPEN_SETTINGS = "handful:open-settings"
export function openSettings(botId: string) {
  window.dispatchEvent(new CustomEvent(OPEN_SETTINGS, { detail: botId }))
}

let loading: Promise<Defaults> | null = null

// useDefaults loads the global model and effort and the choices once per page.
export function useDefaults(): Defaults | null {
  const [d, setD] = useState<Defaults | null>(null)
  useEffect(() => {
    loading ??= api.defaults().catch((e: unknown) => {
      loading = null
      throw e
    })
    let live = true
    loading.then(
      (v) => live && setD(v),
      () => {},
    )
    return () => {
      live = false
    }
  }, [])
  return d
}

// NOTHING_INHERITED is what a bot inherits when no default applies to it.
export const NOTHING_INHERITED: { model: Inherited; effort: Inherited } = {
  model: { value: "", source: "claude-code" },
  effort: { value: "", source: "claude-code" },
}

// MODEL_EXAMPLES are the placeholders of the custom model field.
const MODEL_EXAMPLES: Record<Engine, string> = {
  claude: "claude-opus-5-5",
  codex: "gpt-5",
  antigravity: "gemini-4-hydrogen",
}

// ModelEffortFields edits a model and an effort. "" inherits; the first option of each
// select names what it would inherit and from where. A bot on another engine than Claude Code
// inherits nothing and gets no Claude aliases.
export function ModelEffortFields({
  id,
  engine = "claude",
  modelLabel = "Model",
  effortLabel = "Effort",
  model,
  effort,
  onModel,
  onEffort,
  inherited,
  defaults,
  invalid,
}: {
  id: string
  engine?: Engine
  modelLabel?: string
  effortLabel?: string
  model: string
  effort: string
  onModel: (v: string) => void
  onEffort: (v: string) => void
  inherited: { model: Inherited; effort: Inherited }
  defaults: Defaults | null
  invalid?: string | null
}) {
  const claude = onClaudeCode(engine)
  const aliases = claude ? (defaults?.modelAliases ?? FALLBACK_ALIASES) : []
  const from = claude ? inherited : NOTHING_INHERITED
  const levels = defaults?.effortLevels ?? ["low", "medium", "high", "xhigh", "max"]
  // custom keeps the custom field open while its text is empty or happens to be an alias.
  const [custom, setCustom] = useState(selectValue(model, aliases) === CUSTOM)
  const shown = custom ? CUSTOM : selectValue(model, aliases)
  const errorId = `${id}-model-error`
  return (
    <>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={`${id}-model`}>{modelLabel}</Label>
        <OptionSelect
          id={`${id}-model`}
          value={shown}
          options={[
            { value: "", label: defaultModelOption(from.model, aliases, engine) },
            ...aliases.map((a) => ({ value: a, label: modelName(a, aliases) })),
            { value: CUSTOM, label: "Custom model ID…" },
          ]}
          onChange={(v) => {
            setCustom(v === CUSTOM)
            onModel(v === CUSTOM ? (selectValue(model, aliases) === CUSTOM ? model : "") : v)
          }}
        />
        {custom && (
          <>
            <Label htmlFor={`${id}-model-custom`} className="text-muted-foreground text-xs">
              Custom model ID
            </Label>
            <Input
              id={`${id}-model-custom`}
              className="font-mono"
              placeholder={MODEL_EXAMPLES[engine]}
              value={model}
              aria-invalid={invalid ? true : undefined}
              aria-describedby={invalid ? errorId : undefined}
              onChange={(e) => onModel(e.target.value.trim())}
            />
            {invalid && (
              <p id={errorId} className="text-destructive text-xs">
                {invalid}
              </p>
            )}
          </>
        )}
      </div>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={`${id}-effort`}>{effortLabel}</Label>
        <OptionSelect
          id={`${id}-effort`}
          value={effort}
          options={[
            { value: "", label: defaultEffortOption(from.effort, engine) },
            ...levels.map((l) => ({ value: l, label: effortName(l) })),
          ]}
          onChange={onEffort}
        />
        {!claude && <p className="text-muted-foreground text-xs">Not every model has every level.</p>}
        {claude && (effort === "xhigh" || effort === "max") && (
          <p className="text-muted-foreground text-xs">
            Models that don't support a level run at the nearest lower one.
          </p>
        )}
      </div>
      {claude && (
        <button
          type="button"
          className="text-muted-foreground self-start text-xs underline"
          onClick={() => openSettingsPage("general")}
        >
          Change the defaults in Settings
        </button>
      )}
    </>
  )
}

// ModelChip shows a bot's model and effort. It turns amber with a warning icon when the engine
// ran another model than the one asked for.
export function ModelChip({
  effective,
  engine,
  aliases,
  onClick,
  prefix = "",
  suffix = "",
  who = "",
  action = "Open settings.",
}: {
  effective: Effective
  engine?: Engine
  aliases: string[]
  onClick?: () => void
  prefix?: string
  suffix?: string
  // who names the bot in the label only, where the chip sits next to its name.
  who?: string
  action?: string
}) {
  const warn = Boolean(effective.modelMismatch)
  const label = `${who ? `${who}: ` : ""}${prefix}${chipLabel(effective, aliases, engine)}${suffix ? ` ${suffix}` : ""}${onClick ? ` ${action}` : ""}`
  return (
    <button
      type="button"
      className={cn(
        "inline-flex max-w-full min-w-0 shrink items-center gap-1 rounded-full border px-2 py-0.5 text-xs",
        warn ? "border-attention/50 bg-attention-surface text-attention-foreground" : "text-muted-foreground",
        onClick ? "hover:bg-muted transition-colors duration-(--duration-fast)" : "cursor-default",
      )}
      aria-label={label}
      title={label}
      onClick={onClick}
    >
      {warn && <AlertTriangle className="size-3.5 shrink-0" aria-hidden />}
      <span className="truncate">
        {prefix && <span>{prefix}</span>}
        {chipText(effective, aliases)}
        {suffix && <span> {suffix}</span>}
      </span>
    </button>
  )
}

// Hint shows text on hover and on keyboard focus of its child.
export function Hint({ text, children }: { text: string | null; children: ReactNode }) {
  if (!text) return <>{children}</>
  return (
    <Tooltip.Provider delayDuration={300}>
      <Tooltip.Root>
        <Tooltip.Trigger asChild>{children}</Tooltip.Trigger>
        <Tooltip.Portal>
          <Tooltip.Content
            sideOffset={4}
            className="bg-popover text-popover-foreground z-50 rounded-md border px-2 py-1 text-xs shadow-md"
          >
            {text}
          </Tooltip.Content>
        </Tooltip.Portal>
      </Tooltip.Root>
    </Tooltip.Provider>
  )
}
