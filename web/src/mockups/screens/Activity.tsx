import * as React from "react"
import { CalendarIcon, DownloadIcon } from "lucide-react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Calendar } from "@/components/ui/calendar"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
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
import { Actor, PageHeader } from "../bits"
import { activityLog, agentNames, people } from "../data"

const actions = Array.from(new Set(activityLog.map((a) => a.action)))

export function ActivityScreen() {
  const [kind, setKind] = React.useState<string[]>(["all"])
  const [actor, setActor] = React.useState("all")
  const [action, setAction] = React.useState("all")
  const [range, setRange] = React.useState<{ from?: Date; to?: Date }>({
    from: new Date(2026, 10, 23),
    to: new Date(2026, 10, 29),
  })

  const k = kind[0] ?? "all"
  const rows = activityLog.filter(
    (a) =>
      (k === "all" ||
        (k === "people" && a.type === "user") ||
        (k === "agents" && a.type === "agent") ||
        (k === "system" && a.type === "system")) &&
      (actor === "all" || a.actor === actor) &&
      (action === "all" || a.action === action)
  )

  return (
    <>
      <PageHeader
        title="Activity log"
        description="Every change in this install, who made it and how. Append-only; admins only."
      >
        <Button variant="outline" size="sm">
          <DownloadIcon /> Export CSV
        </Button>
      </PageHeader>

      <div className="flex flex-wrap items-center gap-2">
        <ToggleGroup
          variant="outline"
          spacing={0}
          value={kind}
          onValueChange={(v) => setKind(v.length ? v : ["all"])}
        >
          <ToggleGroupItem value="all">All</ToggleGroupItem>
          <ToggleGroupItem value="people">People</ToggleGroupItem>
          <ToggleGroupItem value="agents">Agents</ToggleGroupItem>
          <ToggleGroupItem value="system">System</ToggleGroupItem>
        </ToggleGroup>
        <NativeSelect value={actor} onChange={(e) => setActor(e.target.value)}>
          <NativeSelectOption value="all">Any actor</NativeSelectOption>
          {[...people, ...agentNames, "Telltale"].map((n) => (
            <NativeSelectOption key={n} value={n}>
              {n}
            </NativeSelectOption>
          ))}
        </NativeSelect>
        <NativeSelect
          value={action}
          onChange={(e) => setAction(e.target.value)}
        >
          <NativeSelectOption value="all">Any action</NativeSelectOption>
          {actions.map((a) => (
            <NativeSelectOption key={a} value={a}>
              {a}
            </NativeSelectOption>
          ))}
        </NativeSelect>
        <Popover>
          <PopoverTrigger render={<Button variant="outline" size="default" />}>
            <CalendarIcon />
            {range.from?.toLocaleDateString("en-GB", {
              day: "2-digit",
              month: "short",
            })}{" "}
            –{" "}
            {range.to?.toLocaleDateString("en-GB", {
              day: "2-digit",
              month: "short",
            })}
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
        <span className="ml-auto text-xs text-muted-foreground">
          {rows.length} entries
        </span>
      </div>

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
            {rows.map((a, i) => (
              <TableRow key={i}>
                <TableCell className="font-mono text-xs">
                  <div>29 Nov</div>
                  <div className="text-muted-foreground">{a.time}</div>
                </TableCell>
                <TableCell>
                  <Actor name={a.actor} type={a.type} />
                </TableCell>
                <TableCell>
                  <Badge variant="outline">{a.via}</Badge>
                </TableCell>
                <TableCell className="whitespace-normal">
                  <div className="font-mono text-xs">{a.action}</div>
                  {a.detail ? (
                    <div className="text-xs text-muted-foreground">
                      {a.detail}
                      {a.action === "issue.resolve.proposed" ? (
                        <>
                          {" "}
                          · <b>awaiting approval</b>
                        </>
                      ) : null}
                    </div>
                  ) : null}
                </TableCell>
                <TableCell className="font-medium">{a.target}</TableCell>
                <TableCell className="text-muted-foreground">
                  {a.project}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </>
  )
}
