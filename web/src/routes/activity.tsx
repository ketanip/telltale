import * as React from "react"
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query"
import { CalendarIcon, DownloadIcon, XIcon } from "lucide-react"

import type { ActivityEntry } from "@/api"
import {
  exportActivityOptions,
  listActivityInfiniteOptions,
} from "@/api/@tanstack/react-query.gen"
import {
  AgentBadge,
  EmptyNote,
  fail,
  ListSkeleton,
  ProjectSelect,
  useProjects,
  when,
} from "@/components/app/bits"
import { PageHeader } from "@/components/app/page-header"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Calendar } from "@/components/ui/calendar"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/popover"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { initials } from "@/lib/auth"

function Actor({ e }: { e: ActivityEntry }) {
  return (
    <div className="flex items-center gap-2">
      <Avatar className="size-6">
        <AvatarFallback className="text-[10px]">
          {initials(e.actor_name)}
        </AvatarFallback>
      </Avatar>
      <span className="font-medium">{e.actor_name}</span>
      {e.actor_type === "agent" ? <AgentBadge /> : null}
      {e.actor_type === "system" ? (
        <Badge variant="outline">system</Badge>
      ) : null}
    </div>
  )
}

function detailText(d: unknown) {
  if (d === null || d === undefined) return ""
  if (typeof d === "string") return d
  try {
    return JSON.stringify(d)
  } catch {
    return ""
  }
}

type Filters = {
  actor_type?: "user" | "agent" | "system"
  project?: string
  action?: string
  target_type?: string
  from?: string
  to?: string
}

export function ActivityPage() {
  const qc = useQueryClient()
  const { projects } = useProjects()
  const [kind, setKind] = React.useState<string[]>(["all"])
  const [project, setProject] = React.useState("")
  const [action, setAction] = React.useState("")
  const [target, setTarget] = React.useState("")
  const [range, setRange] = React.useState<{ from?: Date; to?: Date }>({})
  const k = kind[0] ?? "all"
  const filters: Filters = {
    actor_type: k === "all" ? undefined : (k as Filters["actor_type"]),
    project: project || undefined,
    action: action || undefined,
    target_type: target || undefined,
    from: range.from?.toISOString(),
    to: range.to
      ? new Date(range.to.getTime() + 86_400_000 - 1).toISOString()
      : undefined,
  }
  const q = useInfiniteQuery({
    ...listActivityInfiniteOptions({ query: { ...filters, limit: 50 } }),
    initialPageParam: "",
    getNextPageParam: (last) => last.next_cursor || undefined,
  })
  const rows = q.data?.pages.flatMap((p) => p.entries ?? []) ?? []
  const projectName = (id?: number) =>
    id ? (projects.find((p) => p.id === id)?.slug ?? `#${id}`) : "—"

  const [exporting, setExporting] = React.useState(false)
  const download = async (format: "csv" | "json") => {
    setExporting(true)
    try {
      const data = await qc.fetchQuery({
        ...exportActivityOptions({ query: { ...filters, format } }),
        staleTime: 0,
      })
      const text =
        typeof data === "string" ? data : JSON.stringify(data, null, 2)
      const url = URL.createObjectURL(
        new Blob([text], {
          type: format === "csv" ? "text/csv" : "application/json",
        })
      )
      const a = document.createElement("a")
      a.href = url
      a.download = `activity.${format}`
      a.click()
      URL.revokeObjectURL(url)
    } catch (err) {
      fail(err, "Export failed")
    } finally {
      setExporting(false)
    }
  }
  const fmt = (d?: Date) =>
    d?.toLocaleDateString("en-GB", { day: "2-digit", month: "short" })
  return (
    <>
      <PageHeader
        title="Activity log"
        description="Every change in this install, who made it and how. Append-only; admins only."
      >
        <DropdownMenu>
          <DropdownMenuTrigger
            render={<Button variant="outline" size="sm" disabled={exporting} />}
          >
            <DownloadIcon /> Export
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuItem onClick={() => void download("csv")}>
              CSV
            </DropdownMenuItem>
            <DropdownMenuItem onClick={() => void download("json")}>
              JSON
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </PageHeader>

      <div className="flex flex-wrap items-center gap-2">
        <ToggleGroup
          variant="outline"
          spacing={0}
          value={kind}
          onValueChange={(v) => setKind(v.length ? v : ["all"])}
        >
          <ToggleGroupItem value="all">All</ToggleGroupItem>
          <ToggleGroupItem value="user">People</ToggleGroupItem>
          <ToggleGroupItem value="agent">Agents</ToggleGroupItem>
          <ToggleGroupItem value="system">System</ToggleGroupItem>
        </ToggleGroup>
        <div className="w-44">
          <ProjectSelect
            value={project}
            onChange={setProject}
            all="Any project"
          />
        </div>
        <Input
          className="w-44"
          aria-label="Action"
          placeholder="Action, e.g. issue.resolve"
          value={action}
          onChange={(e) => setAction(e.target.value)}
        />
        <Input
          className="w-36"
          aria-label="Target type"
          placeholder="Target type"
          value={target}
          onChange={(e) => setTarget(e.target.value)}
        />
        <Popover>
          <PopoverTrigger render={<Button variant="outline" />}>
            <CalendarIcon />
            {range.from
              ? `${fmt(range.from)} – ${fmt(range.to ?? range.from)}`
              : "Any time"}
          </PopoverTrigger>
          <PopoverContent className="w-auto p-0" align="start">
            <Calendar
              mode="range"
              selected={
                range.from ? { from: range.from, to: range.to } : undefined
              }
              onSelect={(r) => setRange(r ?? {})}
            />
          </PopoverContent>
        </Popover>
        {range.from ? (
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label="Clear dates"
            onClick={() => setRange({})}
          >
            <XIcon />
          </Button>
        ) : null}
        <span className="ml-auto text-xs text-muted-foreground">
          {rows.length} loaded
        </span>
      </div>

      {q.isPending ? (
        <ListSkeleton />
      ) : rows.length === 0 ? (
        <EmptyNote title="No activity matches these filters" />
      ) : (
        <div className="border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Time</TableHead>
                <TableHead>Actor</TableHead>
                <TableHead>Via</TableHead>
                <TableHead>Action</TableHead>
                <TableHead>Target</TableHead>
                <TableHead>Project</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((e) => (
                <TableRow
                  key={e.id}
                  className={
                    e.actor_type === "agent" ? "bg-muted/40" : undefined
                  }
                >
                  <TableCell className="font-mono text-xs">
                    {when(e.created_at)}
                  </TableCell>
                  <TableCell>
                    <Actor e={e} />
                    {e.actor_type === "agent" && e.trust_level ? (
                      <div className="text-xs text-muted-foreground">
                        trust: {e.trust_level.replace("_", " ")}
                      </div>
                    ) : null}
                  </TableCell>
                  <TableCell>
                    {e.via ? <Badge variant="outline">via {e.via}</Badge> : "—"}
                  </TableCell>
                  <TableCell className="whitespace-normal">
                    <div className="font-mono text-xs">{e.action}</div>
                    <div className="max-w-96 truncate text-xs text-muted-foreground">
                      {detailText(e.details)}
                    </div>
                  </TableCell>
                  <TableCell>
                    {e.target_type}
                    {e.target_id ? ` #${e.target_id}` : ""}
                  </TableCell>
                  <TableCell className="text-muted-foreground">
                    {projectName(e.project_id)}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {q.hasNextPage ? (
        <Button
          variant="outline"
          size="sm"
          className="w-fit"
          disabled={q.isFetchingNextPage}
          onClick={() => void q.fetchNextPage()}
        >
          Load more
        </Button>
      ) : null}
    </>
  )
}
