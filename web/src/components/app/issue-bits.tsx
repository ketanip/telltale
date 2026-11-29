import { formatDistanceToNow } from "date-fns"

import type { IssueSummary } from "@/api"
import { Badge } from "@/components/ui/badge"

export function timeAgo(iso?: string) {
  if (!iso) return "—"
  return formatDistanceToNow(new Date(iso), { addSuffix: true })
}

export function LevelBadge({ level }: { level: string }) {
  return (
    <Badge
      variant={
        level === "warning" || level === "info" ? "outline" : "destructive"
      }
      className="uppercase"
    >
      {level}
    </Badge>
  )
}

type StatusLike = Pick<IssueSummary, "status" | "regressed" | "snoozed">

export function statusLabel(i: StatusLike) {
  if (i.status === "unresolved" && i.regressed) return "regressed"
  if (i.status === "ignored" && i.snoozed) return "snoozed"
  return i.status
}

export function StatusBadge({ issue }: { issue: StatusLike }) {
  const s = statusLabel(issue)
  return (
    <Badge
      variant={
        s === "regressed"
          ? "destructive"
          : s === "resolved" || s === "ignored" || s === "snoozed"
            ? "secondary"
            : "outline"
      }
    >
      {s}
    </Badge>
  )
}
