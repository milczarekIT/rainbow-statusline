/** @jsxImportSource @opentui/solid */
// Rainbow Statusline for OpenCode 1 and 2: collects the session from the TUI API, hands it to the
// rainbow-statusline binary and draws what comes back. All numbers are worked out in the binary.
// OpenCode 1 calls tui(), OpenCode 2 calls setup(); each finds this same file.
import type { TuiPlugin, TuiPluginModule } from "@opencode-ai/plugin/tui"
import type { AssistantMessage } from "@opencode-ai/sdk/v2"
import { createSignal, For } from "solid-js"
import { execFile } from "node:child_process"
import { homedir } from "node:os"
import { isAbsolute } from "node:path"

type Segment = { text: string; fg: string; bold: boolean; dim: boolean }

// A relative path, or running from the project folder, could start a binary the project supplies.
const ENV_BIN = process.env.RAINBOW_STATUSLINE_BIN
// The installer writes the binary's absolute path here in the copy it installs.
const INSTALLED_BIN = ""
const BIN = ENV_BIN && isAbsolute(ENV_BIN) ? ENV_BIN : INSTALLED_BIN || "rainbow-statusline"
const INTERVAL_MS = 1000
const LIMIT_MS = 2000
const DIM = "#6c6c6c"
const BASIC: Record<string, string> = { "31": "#d75f5f", "32": "#5faf5f", "33": "#d7af00", "34": "#5f87d7" }

// Maps the binary's SGR colour to what OpenTUI draws; undefined leaves the theme's colour.
function colour(fg: string): string | undefined {
  if (BASIC[fg]) return BASIC[fg]
  const n = Number(/^38;5;(\d+)$/.exec(fg)?.[1])
  if (!(n >= 16 && n <= 255)) return undefined
  const hex = (v: number) => v.toString(16).padStart(2, "0")
  if (n >= 232) return `#${hex(8 + (n - 232) * 10).repeat(3)}`
  const level = (v: number) => (v === 0 ? 0 : 55 + v * 40)
  const c = n - 16
  return `#${hex(level(Math.floor(c / 36)))}${hex(level(Math.floor(c / 6) % 6))}${hex(level(c % 6))}`
}

const valid = (v: any): v is Segment[][] =>
  Array.isArray(v) &&
  v.every((l) => Array.isArray(l) && l.every((s) => s !== null && typeof s === "object" && typeof s.text === "string"))

// Asks the binary for the lines once a second until stop is called.
function start(collect: () => object, width: () => number) {
  const [lines, setLines] = createSignal<Segment[][]>([])
  let running = false
  let drawn = ""
  const refresh = () => {
    if (running) return
    running = true
    try {
      const payload = JSON.stringify(collect())
      const args = ["--agent", "opencode", "--format", "json"]
      if (width() > 1) args.push("--width", String(width() - 1))
      const child = execFile(BIN, args, { cwd: homedir(), timeout: LIMIT_MS, windowsHide: true }, (err, out) => {
        running = false
        if (err || out === drawn) return
        try {
          const parsed = JSON.parse(out)
          if (valid(parsed)) {
            drawn = out
            setLines(parsed)
          }
        } catch {}
      })
      // A missing binary closes stdin at once; unhandled, that error would take the TUI down.
      child.stdin?.on("error", () => {})
      child.stdin?.end(payload)
    } catch {
      running = false
    }
  }

  refresh()
  const tick = setInterval(refresh, INTERVAL_MS)
  return { lines, stop: () => clearInterval(tick) }
}

const StatusLine = (props: { lines: Segment[][]; ref?: (box: { width: number }) => void }) => (
  <box ref={props.ref} flexDirection="column" flexShrink={0} paddingLeft={1}>
    <For each={props.lines}>
      {(line) => (
        <text>
          <For each={line}>
            {(s) => <span style={{ fg: s.dim ? DIM : colour(s.fg) }}>{s.bold ? <b>{s.text}</b> : s.text}</span>}
          </For>
        </text>
      )}
    </For>
  </box>
)

const tui: TuiPlugin = async (api) => {
  // Everything the binary needs. The home screen has no session: every session field stays absent.
  const collect = () => {
    const route = api.route.current
    const sessionID = route.name === "session" ? (route.params as { sessionID?: string }).sessionID : undefined
    const all = sessionID ? api.state.session.messages(sessionID) : []
    const assistant = all.filter((m): m is AssistantMessage => m.role === "assistant")
    const last = assistant.at(-1)
    const model = last ? `${last.providerID}/${last.modelID}` : api.state.config.model
    const [providerID, ...rest] = (model ?? "").split("/")
    const bash: { cmd: string; start: number; end: number }[] = []
    for (const m of assistant)
      for (const p of api.state.part(m.id))
        if (p.type === "tool" && p.tool === "bash" && p.state.status === "completed") {
          const cmd = String(p.state.input.command ?? "")
          if (cmd.includes("rtk")) bash.push({ cmd, start: p.state.time.start, end: p.state.time.end })
        }
    return {
      sessionID,
      cwd: api.state.path.directory,
      model,
      variant: last?.variant,
      contextLimit: api.state.provider.find((p) => p.id === providerID)?.models[rest.join("/")]?.limit.context,
      started: all[0]?.time.created,
      messages: assistant.map((m) => ({ tokens: m.tokens, cost: m.cost, completed: m.time.completed })),
      bash,
    }
  }

  const { lines, stop } = start(collect, () => api.renderer.width)
  api.lifecycle.onDispose(stop)
  api.slots.register({ slots: { app_bottom: () => <StatusLine lines={lines()} /> } })
}

// The parts of OpenCode 2's plugin context used here. Its package is not a dependency.
type ModelRef = { providerID: string; id: string; variant?: string }
type Tokens = { input: number; output: number; reasoning: number; cache: { read: number; write: number } }
type Location = { directory: string }
type SessionV2 = { model?: ModelRef; cost: number; tokens: Tokens; time: { created: number }; location: Location }
type ToolV2 = {
  type: "tool"
  name: string
  state: { status: string; input: unknown }
  time: { created: number; ran?: number; completed?: number }
}
type AssistantV2 = {
  type: "assistant"
  model: ModelRef
  content: (ToolV2 | { type: "text" | "reasoning" })[]
  cost?: number
  tokens?: Tokens
  time: { completed?: number }
}
type ContextV2 = {
  location?: Location
  renderer: { width: number }
  data: {
    session: {
      get(id: string): SessionV2 | undefined
      message: { list(id: string): (AssistantV2 | { type: "other" })[] }
    }
    location: {
      default(): Location
      model: { list(at?: Location): { providerID: string; id: string; limit: { context: number } }[] | undefined }
    }
  }
  ui: {
    router: { current(): { type: string; sessionID?: string } }
    model: { current(): { providerID: string; modelID: string; variant?: string } | undefined }
    slot(claim: { append: "app"; render: () => unknown }): () => void
  }
}

const NO_TOKENS: Tokens = { input: 0, output: 0, reasoning: 0, cache: { read: 0, write: 0 } }

const setup = (context: ContextV2) => {
  const { data, ui } = context

  const collect = () => {
    const route = ui.router.current()
    const sessionID = route.type === "session" ? route.sessionID : undefined
    const session = sessionID ? data.session.get(sessionID) : undefined
    const all = sessionID ? data.session.message.list(sessionID) : []
    const assistant = all.filter((m): m is AssistantV2 => m.type === "assistant")
    const picked = ui.model.current()
    const model =
      assistant.at(-1)?.model ??
      session?.model ??
      (picked && { providerID: picked.providerID, id: picked.modelID, variant: picked.variant })
    const bash: { cmd: string; start: number; end?: number }[] = []
    for (const m of assistant)
      for (const p of m.content)
        // Sessions brought over from OpenCode 1 still name the tool bash.
        if (p.type === "tool" && (p.name === "shell" || p.name === "bash") && p.state.status === "completed") {
          const cmd = String((p.state.input as { command?: unknown }).command ?? "")
          if (cmd.includes("rtk")) bash.push({ cmd, start: p.time.ran ?? p.time.created, end: p.time.completed })
        }
    return {
      sessionID,
      cwd: (session?.location ?? context.location ?? data.location.default()).directory,
      model: model && `${model.providerID}/${model.id}`,
      // OpenCode 2 records "default" when no variant is chosen.
      variant: model?.variant === "default" ? undefined : model?.variant,
      contextLimit: data.location.model
        .list(session?.location)
        ?.find((m) => m.providerID === model?.providerID && m.id === model?.id)?.limit.context,
      started: session?.time.created,
      // Only the newest messages are loaded, so the sums come from the session itself.
      // Until it has arrived they are empty, which draws as unknown, not as the sum of a few messages.
      totals: sessionID && { output: session?.tokens.output, reasoning: session?.tokens.reasoning, cost: session?.cost },
      messages: assistant.map((m) => ({
        tokens: m.tokens ?? NO_TOKENS,
        cost: m.cost ?? 0,
        completed: m.time.completed,
      })),
      bash,
    }
  }

  // Vertical session tabs take columns from the slot, so its own width counts once it is laid out.
  let box: { width: number } | undefined
  const { lines, stop } = start(collect, () => box?.width || context.renderer.width)
  ui.slot({ append: "app", render: () => <StatusLine lines={lines()} ref={(b) => (box = b)} /> })
  return stop
}

export default { id: "rainbow.statusline", tui, setup } satisfies TuiPluginModule & { id: string; setup: unknown }
