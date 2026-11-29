import type { Problem } from "@/api"

// Errors thrown by the generated SDK are the parsed RFC 9457 problem body (docs/guides/api.md).
export function asProblem(err: unknown): Problem | null {
  if (err && typeof err === "object" && "status" in err && "title" in err) {
    return err as Problem
  }
  return null
}

export function problemCode(err: unknown): string | undefined {
  return asProblem(err)?.code
}

// A message safe to show a person: the problem's detail (plus field errors), else a fallback.
export function problemMessage(err: unknown): string {
  const p = asProblem(err)
  if (p) {
    const fields = (p.errors ?? [])
      .map((e) => e.message)
      .filter(Boolean)
      .join("; ")
    return [p.detail || p.title, fields].filter(Boolean).join(": ")
  }
  if (err instanceof Error && err.message) return err.message
  return "Something went wrong. Try again."
}
