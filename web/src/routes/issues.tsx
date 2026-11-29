import * as React from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import {
  CheckIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  EyeOffIcon,
  SearchIcon,
  UserPlusIcon,
  XIcon,
} from "lucide-react"

import type { IssueSummary, User } from "@/api"
import {
  bulkAssignIssuesMutation,
  bulkIgnoreIssuesMutation,
  bulkResolveIssuesMutation,
  bulkUnresolveIssuesMutation,
  countIssuesOptions,
  listIssuesOptions,
  listMembersOptions,
  listProjectsOptions,
} from "@/api/@tanstack/react-query.gen"
import { LevelBadge, StatusBadge, timeAgo } from "@/components/app/issue-bits"
import { PageHeader } from "@/components/app/page-header"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Button } from "@/components/ui/button"
import { ButtonGroup } from "@/components/ui/button-group"
import { Checkbox } from "@/components/ui/checkbox"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  InputGroup,
  InputGroupAddon,
  InputGroupInput,
} from "@/components/ui/input-group"
import { Kbd, KbdGroup } from "@/components/ui/kbd"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
import { Skeleton } from "@/components/ui/skeleton"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { toast } from "@/components/ui/toast"
import { initials } from "@/lib/auth"

export const tabs = [
  "unresolved",
  "regressed",
  "ignored",
  "resolved",
  "all",
] as const
export type Tab = (typeof tabs)[number]
export const sorts = ["last_seen", "first_seen", "times_seen", "users"] as const
export type Sort = (typeof sorts)[number]

export type IssuesSearch = {
  q?: string
  project?: string
  sort?: Sort
  tab?: Tab
}

const sortLabel: Record<Sort, string> = {
  last_seen: "last seen",
  first_seen: "first seen",
  times_seen: "events",
  users: "users",
}

const PAGE = 25

function isTyping(t: EventTarget | null) {
  const el = t as HTMLElement | null
  return (
    !!el &&
    (/^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName) || el.isContentEditable)
  )
}

export function IssuesPage({ search }: { search: IssuesSearch }) {
  const navigate = useNavigate()
  const qc = useQueryClient()
  const tab = search.tab ?? "unresolved"
  const sort = search.sort ?? "last_seen"
  const userQuery = search.q ?? ""
  const project = search.project

  const set = (patch: Partial<IssuesSearch>) =>
    void navigate({
      to: "/issues",
      search: (prev: IssuesSearch) => ({ ...prev, ...patch }),
      replace: true,
    })

  // The search box is applied on Enter; keep what is typed separately.
  const [draft, setDraft] = React.useState({
    from: userQuery,
    value: userQuery,
  })
  const text = draft.from === userQuery ? draft.value : userQuery
  const setText = (value: string) => setDraft({ from: userQuery, value })

  // Paging: opaque cursors only go forward, so remember the ones we came through.
  const filterKey = [tab, sort, userQuery, project].join("\u0000")
  const [pages, setPages] = React.useState<{ key: string; cursors: string[] }>({
    key: filterKey,
    cursors: [],
  })
  const cursors = pages.key === filterKey ? pages.cursors : []
  const cursor = cursors[cursors.length - 1]

  const fullQuery = [tab === "all" ? "" : `is:${tab}`, userQuery]
    .filter(Boolean)
    .join(" ")

  const list = useQuery({
    ...listIssuesOptions({
      query: { query: fullQuery, project, sort, cursor, limit: PAGE },
    }),
    placeholderData: (prev) => prev,
    refetchInterval: 30_000,
  })
  const counts = useQuery({
    ...countIssuesOptions({ query: { query: userQuery, project } }),
    placeholderData: (prev) => prev,
    meta: { silent: true },
  })
  const projects = useQuery({
    ...listProjectsOptions(),
    meta: { silent: true },
  })
  const members = useQuery({ ...listMembersOptions(), meta: { silent: true } })
  const byId = React.useMemo(() => {
    const m = new Map<number, User>()
    members.data?.members?.forEach((u) => m.set(u.id, u))
    return m
  }, [members.data])

  const rows: IssueSummary[] = list.data?.issues ?? []
  const nextCursor = list.data?.next_cursor

  // Selection and the keyboard row belong to one page of one filter; they reset when either changes.
  const pageKey = `${filterKey}\u0001${cursor ?? ""}`
  const [sel, setSel] = React.useState({
    key: pageKey,
    ids: [] as number[],
    focus: 0,
  })
  const cur = sel.key === pageKey ? sel : { key: pageKey, ids: [], focus: 0 }
  const selected = cur.ids
  const focus = cur.focus
  const setSelected = (f: number[] | ((s: number[]) => number[])) =>
    setSel((p) => {
      const base = p.key === pageKey ? p : { key: pageKey, ids: [], focus: 0 }
      return { ...base, ids: typeof f === "function" ? f(base.ids) : f }
    })
  const setFocus = (f: number | ((n: number) => number)) =>
    setSel((p) => {
      const base = p.key === pageKey ? p : { key: pageKey, ids: [], focus: 0 }
      return { ...base, focus: typeof f === "function" ? f(base.focus) : f }
    })

  const done =
    (label: string) =>
    (
      r:
        | { changed?: number[] | null; skipped?: number[] | null }
        | { status?: string }
    ) => {
      if ("status" in r && r.status === "approval_required") {
        toast.add({
          type: "info",
          title: "Sent for approval",
          description: "A person must approve this change.",
        })
      } else {
        const c = "changed" in r ? (r.changed?.length ?? 0) : 0
        const s = "skipped" in r ? (r.skipped?.length ?? 0) : 0
        toast.add({
          type: "success",
          title: `${c} issue${c === 1 ? "" : "s"} ${label}`,
          description: s ? `${s} already in that state.` : undefined,
        })
      }
      setSelected([])
      void qc.invalidateQueries()
    }
  const resolve = useMutation({
    ...bulkResolveIssuesMutation(),
    onSuccess: done("resolved"),
  })
  const ignore = useMutation({
    ...bulkIgnoreIssuesMutation(),
    onSuccess: done("ignored"),
  })
  const unresolve = useMutation({
    ...bulkUnresolveIssuesMutation(),
    onSuccess: done("reopened"),
  })
  const assign = useMutation({
    ...bulkAssignIssuesMutation(),
    onSuccess: done("updated"),
  })
  const busy =
    resolve.isPending ||
    ignore.isPending ||
    unresolve.isPending ||
    assign.isPending

  const acting = (ids: number[]) => ({ body: { ids } })

  // j/k move, x selects, e resolves, i ignores, Enter opens (the shortcuts hinted next to the tabs).
  React.useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (isTyping(e.target) || e.metaKey || e.ctrlKey || e.altKey) return
      const row = rows[focus]
      if (e.key === "j") setFocus((f) => Math.min(f + 1, rows.length - 1))
      else if (e.key === "k") setFocus((f) => Math.max(f - 1, 0))
      else if (e.key === "x" && row)
        setSelected((s) =>
          s.includes(row.id) ? s.filter((x) => x !== row.id) : [...s, row.id]
        )
      else if (e.key === "e" && (selected.length || row))
        resolve.mutate(acting(selected.length ? selected : [row.id]))
      else if (e.key === "i" && (selected.length || row))
        ignore.mutate(acting(selected.length ? selected : [row.id]))
      else if (e.key === "Enter" && row)
        void navigate({
          to: "/issues/$issueId",
          params: { issueId: row.short_id },
        })
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  })

  const toggle = (id: number) =>
    setSelected((s) =>
      s.includes(id) ? s.filter((x) => x !== id) : [...s, id]
    )
  const allSelected = rows.length > 0 && selected.length === rows.length

  const countOf = (t: Tab) => {
    const c = counts.data
    if (!c) return undefined
    return t === "all" ? c.unresolved + c.ignored + c.resolved : c[t]
  }

  return (
    <>
      <PageHeader
        title="Issues"
        description="Errors grouped by cause, across all projects."
      />

      <div className="flex flex-wrap items-center gap-2">
        <form
          className="w-full max-w-md"
          onSubmit={(e) => {
            e.preventDefault()
            set({ q: text.trim() || undefined })
          }}
        >
          <InputGroup>
            <InputGroupAddon>
              <SearchIcon />
            </InputGroupAddon>
            <InputGroupInput
              value={text}
              onChange={(e) => setText(e.target.value)}
              placeholder='level:error release:web-shop@2.14.0 browser.name:Chrome "timeout"'
              aria-label="Search issues"
            />
            {text ? (
              <InputGroupAddon align="inline-end">
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-xs"
                  aria-label="Clear search"
                  onClick={() => {
                    setText("")
                    set({ q: undefined })
                  }}
                >
                  <XIcon />
                </Button>
              </InputGroupAddon>
            ) : null}
          </InputGroup>
        </form>
        <NativeSelect
          value={project ?? ""}
          onChange={(e) => set({ project: e.target.value || undefined })}
          aria-label="Project"
        >
          <NativeSelectOption value="">All projects</NativeSelectOption>
          {projects.data?.projects?.map((p) => (
            <NativeSelectOption key={p.id} value={p.slug}>
              {p.slug}
            </NativeSelectOption>
          ))}
        </NativeSelect>
        <NativeSelect
          value={sort}
          onChange={(e) => set({ sort: e.target.value as Sort })}
          aria-label="Sort"
        >
          {sorts.map((s) => (
            <NativeSelectOption key={s} value={s}>
              Sort: {sortLabel[s]}
            </NativeSelectOption>
          ))}
        </NativeSelect>
      </div>
      {list.error &&
      (list.error as { code?: string }).code === "invalid_query" ? (
        <p className="text-sm text-destructive">
          {(list.error as { detail?: string }).detail}
        </p>
      ) : null}

      <div className="flex flex-wrap items-center justify-between gap-2">
        <Tabs value={tab} onValueChange={(v) => set({ tab: String(v) as Tab })}>
          <TabsList>
            {tabs.map((t) => (
              <TabsTrigger key={t} value={t} className="capitalize">
                {t}
                {countOf(t) !== undefined ? (
                  <span className="ml-1 text-xs text-muted-foreground tabular-nums">
                    {countOf(t)?.toLocaleString()}
                  </span>
                ) : null}
              </TabsTrigger>
            ))}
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
            <Kbd>x</Kbd> select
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
            <Button
              variant="outline"
              size="sm"
              disabled={busy}
              onClick={() => resolve.mutate(acting(selected))}
            >
              <CheckIcon /> Resolve
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={busy}
              onClick={() => ignore.mutate(acting(selected))}
            >
              <EyeOffIcon /> Ignore
            </Button>
            {tab === "resolved" || tab === "ignored" ? (
              <Button
                variant="outline"
                size="sm"
                disabled={busy}
                onClick={() => unresolve.mutate(acting(selected))}
              >
                Reopen
              </Button>
            ) : null}
            <DropdownMenu>
              <DropdownMenuTrigger
                render={<Button variant="outline" size="sm" disabled={busy} />}
              >
                <UserPlusIcon /> Assign
              </DropdownMenuTrigger>
              <DropdownMenuContent align="start">
                <DropdownMenuItem
                  onClick={() =>
                    assign.mutate({ body: { ids: selected, user_id: 0 } })
                  }
                >
                  Unassigned
                </DropdownMenuItem>
                {members.data?.members
                  ?.filter((u) => u.active)
                  .map((u) => (
                    <DropdownMenuItem
                      key={u.id}
                      onClick={() =>
                        assign.mutate({
                          body: { ids: selected, user_id: u.id },
                        })
                      }
                    >
                      {u.display_name || u.username}
                    </DropdownMenuItem>
                  ))}
              </DropdownMenuContent>
            </DropdownMenu>
          </ButtonGroup>
        </div>
      ) : null}

      <div className="border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="w-8">
                <Checkbox
                  checked={allSelected}
                  onCheckedChange={() =>
                    setSelected(allSelected ? [] : rows.map((r) => r.id))
                  }
                  aria-label="Select all"
                />
              </TableHead>
              <TableHead>Issue</TableHead>
              <TableHead>Status</TableHead>
              <TableHead className="text-right">Events</TableHead>
              <TableHead className="text-right">Users</TableHead>
              <TableHead>Assignee</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.isPending
              ? Array.from({ length: 6 }, (_, i) => (
                  <TableRow key={i}>
                    <TableCell colSpan={6}>
                      <Skeleton className="h-8 w-full" />
                    </TableCell>
                  </TableRow>
                ))
              : null}
            {!list.isPending && rows.length === 0 ? (
              <TableRow>
                <TableCell
                  colSpan={6}
                  className="py-10 text-center text-sm text-muted-foreground"
                >
                  No issues match.
                </TableCell>
              </TableRow>
            ) : null}
            {rows.map((i, idx) => {
              const a = i.assignee_user_id
                ? byId.get(i.assignee_user_id)
                : undefined
              return (
                <TableRow
                  key={i.id}
                  data-state={selected.includes(i.id) ? "selected" : undefined}
                  className={
                    idx === focus
                      ? "cursor-pointer bg-muted/40"
                      : "cursor-pointer"
                  }
                  onClick={() =>
                    void navigate({
                      to: "/issues/$issueId",
                      params: { issueId: i.short_id },
                    })
                  }
                >
                  <TableCell onClick={(e) => e.stopPropagation()}>
                    <Checkbox
                      checked={selected.includes(i.id)}
                      onCheckedChange={() => toggle(i.id)}
                      aria-label={`Select ${i.short_id}`}
                    />
                  </TableCell>
                  <TableCell className="max-w-xl whitespace-normal">
                    <div className="flex items-center gap-2">
                      <LevelBadge level={i.level} />
                      <Link
                        to="/issues/$issueId"
                        params={{ issueId: i.short_id }}
                        onClick={(e) => e.stopPropagation()}
                        className="truncate font-medium hover:underline"
                      >
                        {i.title}
                      </Link>
                    </div>
                    <div className="mt-1 text-xs text-muted-foreground">
                      {i.short_id} · {i.culprit} · last seen{" "}
                      {timeAgo(i.last_seen)} · first seen{" "}
                      {timeAgo(i.first_seen)}
                    </div>
                  </TableCell>
                  <TableCell>
                    <StatusBadge issue={i} />
                  </TableCell>
                  <TableCell className="text-right tabular-nums">
                    {i.times_seen.toLocaleString()}
                  </TableCell>
                  <TableCell className="text-right tabular-nums">
                    {i.user_count.toLocaleString()}
                  </TableCell>
                  <TableCell>
                    {i.assignee_user_id ? (
                      <Avatar
                        className="size-6"
                        title={a?.display_name || a?.username}
                      >
                        <AvatarFallback className="text-[10px]">
                          {a ? initials(a.display_name || a.username) : "?"}
                        </AvatarFallback>
                      </Avatar>
                    ) : (
                      <span className="text-xs text-muted-foreground">—</span>
                    )}
                  </TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      </div>

      <div className="flex items-center justify-between">
        <span className="text-xs text-muted-foreground">
          Page {cursors.length + 1}
          {rows.length ? ` · ${rows.length} shown` : ""}
        </span>
        <ButtonGroup>
          <Button
            variant="outline"
            size="sm"
            disabled={cursors.length === 0}
            onClick={() =>
              setPages({ key: filterKey, cursors: cursors.slice(0, -1) })
            }
          >
            <ChevronLeftIcon /> Previous
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={!nextCursor}
            onClick={() =>
              nextCursor &&
              setPages({ key: filterKey, cursors: [...cursors, nextCursor] })
            }
          >
            Next <ChevronRightIcon />
          </Button>
        </ButtonGroup>
      </div>
    </>
  )
}
