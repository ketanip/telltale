// The stored event is Sentry event JSON (payload: unknown in the API). These read the parts the issue
// screen shows, defensively: SDKs differ in what they send.
type Rec = Record<string, unknown>
const rec = (v: unknown): Rec => (v && typeof v === "object" ? (v as Rec) : {})
const str = (v: unknown) => (typeof v === "string" ? v : undefined)
const num = (v: unknown) => (typeof v === "number" ? v : undefined)

export type Frame = {
  file: string
  fn: string
  line?: number
  col?: number
  inApp: boolean
  context: [number, string][]
}

export type ExceptionValue = {
  type: string
  value: string
  handled?: boolean
  frames: Frame[] // newest first
}

export function parseExceptions(payload: unknown): ExceptionValue[] {
  const ex = rec(rec(payload).exception)
  const values = Array.isArray(ex.values)
    ? ex.values
    : Array.isArray(rec(payload).exception)
      ? (rec(payload).exception as unknown[])
      : []
  return values.map((raw) => {
    const v = rec(raw)
    const frames = Array.isArray(rec(v.stacktrace).frames)
      ? (rec(v.stacktrace).frames as unknown[])
      : []
    return {
      type: str(v.type) ?? "Error",
      value: str(v.value) ?? "",
      handled:
        typeof rec(v.mechanism).handled === "boolean"
          ? (rec(v.mechanism).handled as boolean)
          : undefined,
      frames: frames
        .map((fr): Frame => {
          const f = rec(fr)
          const line = num(f.lineno)
          const pre = Array.isArray(f.pre_context)
            ? (f.pre_context as string[])
            : []
          const post = Array.isArray(f.post_context)
            ? (f.post_context as string[])
            : []
          const ctx: [number, string][] = []
          if (line !== undefined && str(f.context_line) !== undefined) {
            pre.forEach((c, i) => ctx.push([line - pre.length + i, c]))
            ctx.push([line, str(f.context_line)!])
            post.forEach((c, i) => ctx.push([line + 1 + i, c]))
          }
          return {
            file:
              str(f.filename) ??
              str(f.abs_path) ??
              str(f.module) ??
              "<unknown>",
            fn: str(f.function) ?? "<anonymous>",
            line,
            col: num(f.colno),
            inApp: f.in_app === true,
            context: ctx,
          }
        })
        .reverse(),
    }
  })
}

export type Crumb = {
  time: string
  category: string
  message: string
  level: string
}

export function parseBreadcrumbs(payload: unknown): Crumb[] {
  const b = rec(payload).breadcrumbs
  const list = Array.isArray(b)
    ? b
    : Array.isArray(rec(b).values)
      ? (rec(b).values as unknown[])
      : []
  return list.map((raw) => {
    const c = rec(raw)
    const ts = c.timestamp
    const time =
      typeof ts === "number"
        ? new Date(ts * 1000).toISOString().slice(11, 23)
        : typeof ts === "string"
          ? ts.slice(11, 23) || ts
          : ""
    const data =
      c.data && Object.keys(rec(c.data)).length
        ? ` ${JSON.stringify(c.data)}`
        : ""
    return {
      time,
      category: str(c.category) ?? str(c.type) ?? "default",
      message: (str(c.message) ?? "") + data,
      level: str(c.level) ?? "info",
    }
  })
}

export function eventMessage(payload: unknown): string | undefined {
  const p = rec(payload)
  return (
    str(p.message) ??
    str(rec(p.logentry).formatted) ??
    str(rec(p.logentry).message)
  )
}
