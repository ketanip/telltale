import * as React from "react"
import {
  BotIcon,
  BookmarkIcon,
  DownloadIcon,
  CheckIcon,
  EyeOffIcon,
  MergeIcon,
  RadioIcon,
  SearchIcon,
  UserPlusIcon,
} from "lucide-react"

import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { ButtonGroup } from "@/components/ui/button-group"
import { Checkbox } from "@/components/ui/checkbox"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Kbd, KbdGroup } from "@/components/ui/kbd"
import {
  InputGroup,
  InputGroupAddon,
  InputGroupInput,
} from "@/components/ui/input-group"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { LevelBadge, PageHeader, Sparkline, StatusBadge } from "../bits"
import { issues, projects } from "../data"
import { go } from "../Shell"

const saved = [
  "Unassigned in production",
  "Regressions this week",
  "checkout-api errors",
]

export function IssuesScreen() {
  const [tab, setTab] = React.useState("unresolved")
  const [selected, setSelected] = React.useState<string[]>([])

  const rows = issues.filter((i) =>
    tab === "all"
      ? true
      : tab === "unresolved"
        ? i.status === "unresolved" || i.status === "regressed"
        : i.status === tab
  )
  const toggle = (id: string) =>
    setSelected((s) =>
      s.includes(id) ? s.filter((x) => x !== id) : [...s, id]
    )

  return (
    <>
      <PageHeader
        title="Issues"
        description="Errors grouped by cause, across all projects."
      >
        <Badge variant="outline" className="gap-1.5">
          <RadioIcon className="size-3 text-destructive" /> Live · 12 events/s
        </Badge>
        <DropdownMenu>
          <DropdownMenuTrigger render={<Button variant="outline" size="sm" />}>
            <DownloadIcon /> Export
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuItem>Export as CSV</DropdownMenuItem>
            <DropdownMenuItem>Export as JSON</DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </PageHeader>

      <div className="flex flex-wrap items-center gap-2">
        <span className="text-xs text-muted-foreground">Saved searches:</span>
        {saved.map((s) => (
          <Button key={s} variant="outline" size="xs">
            <BookmarkIcon /> {s}
          </Button>
        ))}
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <InputGroup className="max-w-md">
          <InputGroupAddon>
            <SearchIcon />
          </InputGroupAddon>
          <InputGroupInput placeholder="is:unresolved release:web-shop@2.14.0 browser:Chrome" />
        </InputGroup>
        <NativeSelect defaultValue="all">
          <NativeSelectOption value="all">All projects</NativeSelectOption>
          {projects.map((p) => (
            <NativeSelectOption key={p.slug} value={p.slug}>
              {p.slug}
            </NativeSelectOption>
          ))}
        </NativeSelect>
        <NativeSelect defaultValue="production">
          <NativeSelectOption value="production">production</NativeSelectOption>
          <NativeSelectOption value="staging">staging</NativeSelectOption>
        </NativeSelect>
        <NativeSelect defaultValue="last">
          <NativeSelectOption value="last">Sort: last seen</NativeSelectOption>
          <NativeSelectOption value="events">Sort: events</NativeSelectOption>
          <NativeSelectOption value="users">Sort: users</NativeSelectOption>
        </NativeSelect>
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2">
        <Tabs value={tab} onValueChange={(v) => setTab(String(v))}>
          <TabsList>
            <TabsTrigger value="unresolved">Unresolved</TabsTrigger>
            <TabsTrigger value="regressed">Regressed</TabsTrigger>
            <TabsTrigger value="ignored">Ignored</TabsTrigger>
            <TabsTrigger value="resolved">Resolved</TabsTrigger>
            <TabsTrigger value="all">All</TabsTrigger>
          </TabsList>
        </Tabs>
        <div className="flex items-center gap-3 text-xs text-muted-foreground">
          <span className="flex items-center gap-1">
            <KbdGroup>
              <Kbd>j</Kbd>
              <Kbd>k</Kbd>
            </KbdGroup>{" "}
            move
          </span>
          <span className="flex items-center gap-1">
            <Kbd>e</Kbd> resolve
          </span>
          <span className="flex items-center gap-1">
            <Kbd>i</Kbd> ignore
          </span>
        </div>
      </div>

      {selected.length > 0 ? (
        <div className="flex items-center gap-3 border bg-muted/40 px-3 py-2">
          <span className="text-sm">{selected.length} selected</span>
          <ButtonGroup>
            <Button variant="outline" size="sm">
              <CheckIcon /> Resolve
            </Button>
            <Button variant="outline" size="sm">
              <EyeOffIcon /> Ignore
            </Button>
            <Button variant="outline" size="sm">
              <UserPlusIcon /> Assign
            </Button>
            <Button variant="outline" size="sm" disabled={selected.length < 2}>
              <MergeIcon /> Merge
            </Button>
          </ButtonGroup>
        </div>
      ) : null}

      <div className="border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="w-8" />
              <TableHead>Issue</TableHead>
              <TableHead>Status</TableHead>
              <TableHead>Last 24 h</TableHead>
              <TableHead className="text-right">Events</TableHead>
              <TableHead className="text-right">Users</TableHead>
              <TableHead>Assignee</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((i) => (
              <TableRow
                key={i.id}
                className="cursor-pointer"
                onClick={() => go(`/issue/${i.id}`)}
              >
                <TableCell onClick={(e) => e.stopPropagation()}>
                  <Checkbox
                    checked={selected.includes(i.id)}
                    onCheckedChange={() => toggle(i.id)}
                  />
                </TableCell>
                <TableCell className="max-w-xl whitespace-normal">
                  <div className="flex items-center gap-2">
                    <LevelBadge level={i.level} />
                    <span className="truncate font-medium">{i.title}</span>
                    {i.id === "WEB-SHOP-142" ? (
                      <Badge variant="secondary" className="gap-1">
                        <BotIcon /> claimed by claude-fixer
                      </Badge>
                    ) : null}
                  </div>
                  <div className="mt-1 text-xs text-muted-foreground">
                    {i.id} · {i.culprit} · last seen {i.lastSeen} · first seen{" "}
                    {i.firstSeen}
                  </div>
                </TableCell>
                <TableCell>
                  <StatusBadge status={i.status} />
                </TableCell>
                <TableCell>
                  <Sparkline data={i.trend} />
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {i.events.toLocaleString()}
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {i.users.toLocaleString()}
                </TableCell>
                <TableCell>
                  {i.assignee ? (
                    <Avatar className="size-6">
                      <AvatarFallback className="text-[10px]">
                        {i.assignee}
                      </AvatarFallback>
                    </Avatar>
                  ) : (
                    <span className="text-xs text-muted-foreground">—</span>
                  )}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </>
  )
}
