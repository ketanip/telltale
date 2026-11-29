import { BotIcon } from "lucide-react"
import { Bar, BarChart } from "recharts"

import { Badge } from "@/components/ui/badge"
import { ChartContainer, type ChartConfig } from "@/components/ui/chart"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import type {
  ActorType,
  IssueStatus,
  Level,
  MonitorStatus,
  TrustLevel,
  Via,
} from "./data"

const statusVariant: Record<
  IssueStatus,
  "default" | "secondary" | "destructive" | "outline"
> = {
  unresolved: "outline",
  regressed: "destructive",
  resolved: "secondary",
  ignored: "secondary",
}

export function StatusBadge({ status }: { status: IssueStatus }) {
  return <Badge variant={statusVariant[status]}>{status}</Badge>
}

export function LevelBadge({ level }: { level: Level }) {
  return (
    <Badge
      variant={level === "warning" ? "outline" : "destructive"}
      className="uppercase"
    >
      {level}
    </Badge>
  )
}

export function MonitorBadge({ status }: { status: MonitorStatus }) {
  const bad = status === "failed" || status === "missed" || status === "down"
  return (
    <Badge
      variant={bad ? "destructive" : status === "ok" ? "secondary" : "outline"}
    >
      {status}
    </Badge>
  )
}

const sparkConfig = {
  v: { label: "Events", color: "var(--chart-3)" },
} satisfies ChartConfig

export function Sparkline({
  data,
  className,
}: {
  data: number[]
  className?: string
}) {
  return (
    <ChartContainer config={sparkConfig} className={className ?? "h-8 w-28"}>
      <BarChart
        data={data.map((v) => ({ v }))}
        margin={{ top: 0, right: 0, bottom: 0, left: 0 }}
      >
        <Bar dataKey="v" fill="var(--color-v)" isAnimationActive={false} />
      </BarChart>
    </ChartContainer>
  )
}

export function PageHeader({
  title,
  description,
  children,
}: {
  title: string
  description?: string
  children?: React.ReactNode
}) {
  return (
    <div className="flex flex-wrap items-end justify-between gap-3">
      <div>
        <h1 className="text-lg font-semibold">{title}</h1>
        {description ? (
          <p className="text-sm text-muted-foreground">{description}</p>
        ) : null}
      </div>
      <div className="flex flex-wrap items-center gap-2">{children}</div>
    </div>
  )
}

export function AgentBadge() {
  return (
    <Badge variant="secondary" className="gap-1">
      <BotIcon /> agent
    </Badge>
  )
}

export function ViaBadge({ via }: { via: Via }) {
  return <Badge variant="outline">via {via}</Badge>
}

const initials = (n: string) =>
  n
    .split(/[\s-]+/)
    .map((w) => w[0])
    .join("")
    .slice(0, 2)
    .toUpperCase()

export function Actor({ name, type }: { name: string; type: ActorType }) {
  return (
    <div className="flex items-center gap-2">
      {type === "agent" ? (
        <div className="flex size-6 items-center justify-center bg-secondary">
          <BotIcon className="size-3.5" />
        </div>
      ) : (
        <Avatar className="size-6">
          <AvatarFallback className="text-[10px]">
            {type === "system" ? "TT" : initials(name)}
          </AvatarFallback>
        </Avatar>
      )}
      <span className="font-medium">{name}</span>
      {type === "agent" ? <AgentBadge /> : null}
      {type === "system" ? <Badge variant="outline">system</Badge> : null}
    </div>
  )
}

export const trustLabel: Record<TrustLevel, string> = {
  "read-only": "read-only",
  approval: "approval required",
  full: "full access",
}

export function TrustBadge({ trust }: { trust: TrustLevel }) {
  return (
    <Badge
      variant={
        trust === "full"
          ? "destructive"
          : trust === "approval"
            ? "default"
            : "secondary"
      }
    >
      {trustLabel[trust]}
    </Badge>
  )
}
