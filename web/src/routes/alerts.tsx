import * as React from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { PlusIcon, SendIcon, Trash2Icon } from "lucide-react"

import type { AlertRule, Channel, Delivery } from "@/api"
import {
  createAlertRuleMutation,
  deleteAlertRuleMutation,
  listAlertRuleDeliveriesOptions,
  listAlertRulesOptions,
  listChannelsOptions,
  testAlertRuleMutation,
  updateAlertRuleMutation,
} from "@/api/@tanstack/react-query.gen"
import {
  Confirm,
  EmptyNote,
  ListSkeleton,
  NeedsProject,
  ok,
  ProjectSelect,
  useProjectChoice,
  useRefresh,
  when,
} from "@/components/app/bits"
import { PageHeader } from "@/components/app/page-header"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
  FieldSeparator,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemTitle,
} from "@/components/ui/item"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
import { Switch } from "@/components/ui/switch"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"

export const triggers: [string, string][] = [
  ["issue_created", "A new issue is created"],
  ["issue_regressed", "A resolved issue regresses"],
  ["issue_unsnoozed", "A snoozed issue wakes up"],
  ["frequency", "An issue happens N times in a window"],
  ["user_count", "An issue affects N users in a window"],
  ["monitor_missed", "A monitor misses a check-in"],
  ["monitor_failed", "A monitor fails"],
  ["monitor_recovered", "A monitor recovers"],
]
const triggerLabel = Object.fromEntries(triggers)
const needsConfig = (t: string) => t === "frequency" || t === "user_count"

const csv = (s: string) =>
  s
    .split(",")
    .map((x) => x.trim())
    .filter(Boolean)

function describe(r: AlertRule) {
  const parts = [triggerLabel[r.trigger] ?? r.trigger]
  if (needsConfig(r.trigger) && r.config.threshold)
    parts.push(
      `${r.config.threshold} in ${Math.round((r.config.window_seconds ?? 0) / 60)} min`
    )
  const f = r.filters
  if (f.environments?.length) parts.push(`env: ${f.environments.join(", ")}`)
  if (f.levels?.length) parts.push(`level: ${f.levels.join(", ")}`)
  if (f.releases?.length) parts.push(`release: ${f.releases.join(", ")}`)
  return parts.join(" · ")
}

export function AlertsPage() {
  const refresh = useRefresh()
  const { slug, setSlug, projects, isLoading } = useProjectChoice()
  const rules = useQuery({
    ...listAlertRulesOptions({ path: { project: slug } }),
    enabled: slug !== "",
  })
  const channels = useQuery({
    ...listChannelsOptions(),
    meta: { silent: true },
  })
  const chans = channels.data?.channels ?? []
  const [edit, setEdit] = React.useState<AlertRule | "new" | null>(null)
  const [del, setDel] = React.useState<AlertRule | null>(null)
  const [log, setLog] = React.useState<AlertRule | null>(null)
  const toggle = useMutation({
    ...updateAlertRuleMutation(),
    onSuccess: refresh,
  })
  const remove = useMutation({
    ...deleteAlertRuleMutation(),
    onSuccess: () => {
      ok("Rule deleted")
      refresh()
    },
  })
  const test = useMutation({
    ...testAlertRuleMutation(),
    onSuccess: (r) => {
      ok(
        "Test sent",
        "deliveries" in r
          ? `${r.deliveries?.length ?? 0} notification(s) queued. See the delivery log.`
          : r.message
      )
      refresh()
    },
  })
  const nameOf = (id: number) =>
    chans.find((c) => c.id === id)?.name ?? `#${id}`
  return (
    <>
      <PageHeader
        title="Alert rules"
        description="When something happens, decide who hears about it and where."
      >
        <div className="w-48">
          <ProjectSelect value={slug} onChange={setSlug} />
        </div>
        <Button size="sm" disabled={!slug} onClick={() => setEdit("new")}>
          <PlusIcon /> New rule
        </Button>
      </PageHeader>
      {isLoading ? (
        <ListSkeleton />
      ) : projects.length === 0 ? (
        <NeedsProject />
      ) : rules.isLoading ? (
        <ListSkeleton />
      ) : (rules.data?.rules ?? []).length === 0 ? (
        <EmptyNote
          title="No rules in this project"
          description="Add a rule to be told about new issues, regressions or failing monitors."
        />
      ) : (
        <ItemGroup className="gap-3">
          {rules.data?.rules?.map((r) => (
            <Item key={r.id} variant="outline">
              <ItemContent>
                <ItemTitle>{r.name}</ItemTitle>
                <ItemDescription>{describe(r)}</ItemDescription>
                <div className="mt-2 flex flex-wrap gap-1.5">
                  {(r.channel_ids ?? []).map((id) => (
                    <Badge key={id} variant="secondary">
                      {nameOf(id)}
                    </Badge>
                  ))}
                  {r.notify_assignee ? (
                    <Badge variant="outline">assignee</Badge>
                  ) : null}
                  {r.notify_watchers ? (
                    <Badge variant="outline">watchers</Badge>
                  ) : null}
                  {r.notify_owners ? (
                    <Badge variant="outline">owners</Badge>
                  ) : null}
                  {r.throttle_seconds ? (
                    <Badge variant="outline">
                      max 1 alert per issue per{" "}
                      {Math.round(r.throttle_seconds / 60)} min
                    </Badge>
                  ) : null}
                  {r.escalate_after_seconds ? (
                    <Badge variant="outline">
                      escalates after{" "}
                      {Math.round(r.escalate_after_seconds / 60)} min
                    </Badge>
                  ) : null}
                </div>
              </ItemContent>
              <ItemActions>
                <Button variant="ghost" size="sm" onClick={() => setLog(r)}>
                  Deliveries
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  disabled={test.isPending}
                  onClick={() =>
                    test.mutate({ path: { project: slug, rule_id: r.id } })
                  }
                >
                  <SendIcon /> Test
                </Button>
                <Button variant="ghost" size="sm" onClick={() => setEdit(r)}>
                  Edit
                </Button>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={`Delete ${r.name}`}
                  onClick={() => setDel(r)}
                >
                  <Trash2Icon />
                </Button>
                <Switch
                  checked={r.enabled}
                  aria-label={`Enable ${r.name}`}
                  onCheckedChange={(v) =>
                    toggle.mutate({
                      path: { project: slug, rule_id: r.id },
                      body: { enabled: v },
                    })
                  }
                />
              </ItemActions>
            </Item>
          ))}
        </ItemGroup>
      )}
      {edit ? (
        <RuleDialog
          project={slug}
          rule={edit === "new" ? null : edit}
          channels={chans}
          onClose={() => setEdit(null)}
        />
      ) : null}
      {log ? (
        <DeliveriesDialog
          project={slug}
          rule={log}
          onClose={() => setLog(null)}
        />
      ) : null}
      <Confirm
        open={del !== null}
        onOpenChange={(o) => !o && setDel(null)}
        title={`Delete "${del?.name}"?`}
        description="Alerts from this rule stop. Past deliveries stay in the log."
        destructive
        confirmLabel="Delete"
        onConfirm={() =>
          del && remove.mutate({ path: { project: slug, rule_id: del.id } })
        }
      />
    </>
  )
}

function ChannelPicker({
  channels,
  value,
  onChange,
  idp,
}: {
  channels: Channel[]
  value: number[]
  onChange: (v: number[]) => void
  idp: string
}) {
  if (channels.length === 0)
    return (
      <p className="text-xs text-muted-foreground">
        No channels yet. Add one under Notification channels.
      </p>
    )
  return (
    <div className="grid gap-1.5">
      {channels.map((c) => (
        <label
          key={c.id}
          htmlFor={`${idp}-${c.id}`}
          className="flex items-center gap-2 text-sm"
        >
          <Checkbox
            id={`${idp}-${c.id}`}
            checked={value.includes(c.id)}
            onCheckedChange={(v) =>
              onChange(v ? [...value, c.id] : value.filter((x) => x !== c.id))
            }
          />
          {c.name}
          <Badge variant="outline" className="capitalize">
            {c.kind}
          </Badge>
        </label>
      ))}
    </div>
  )
}

function RuleDialog({
  project,
  rule,
  channels,
  onClose,
}: {
  project: string
  rule: AlertRule | null
  channels: Channel[]
  onClose: () => void
}) {
  const refresh = useRefresh()
  const [name, setName] = React.useState(rule?.name ?? "")
  const [trigger, setTrigger] = React.useState(rule?.trigger ?? "issue_created")
  const [threshold, setThreshold] = React.useState(
    String(rule?.config.threshold ?? 10)
  )
  const [windowMin, setWindowMin] = React.useState(
    String(Math.round((rule?.config.window_seconds ?? 3600) / 60))
  )
  const [envs, setEnvs] = React.useState(
    (rule?.filters.environments ?? []).join(", ")
  )
  const [levels, setLevels] = React.useState(
    (rule?.filters.levels ?? []).join(", ")
  )
  const [rels, setRels] = React.useState(
    (rule?.filters.releases ?? []).join(", ")
  )
  const [chIds, setChIds] = React.useState<number[]>(rule?.channel_ids ?? [])
  const [assignee, setAssignee] = React.useState(rule?.notify_assignee ?? false)
  const [watchers, setWatchers] = React.useState(rule?.notify_watchers ?? false)
  const [owners, setOwners] = React.useState(rule?.notify_owners ?? false)
  const [throttle, setThrottle] = React.useState(
    rule?.throttle_seconds ? String(Math.round(rule.throttle_seconds / 60)) : ""
  )
  const [escAfter, setEscAfter] = React.useState(
    rule?.escalate_after_seconds
      ? String(Math.round(rule.escalate_after_seconds / 60))
      : ""
  )
  const [escCh, setEscCh] = React.useState<number[]>(
    rule?.escalation_channel_ids ?? []
  )
  const done = () => {
    ok(rule ? "Rule saved" : "Rule created")
    refresh()
    onClose()
  }
  const create = useMutation({ ...createAlertRuleMutation(), onSuccess: done })
  const update = useMutation({ ...updateAlertRuleMutation(), onSuccess: done })
  const config = needsConfig(trigger)
    ? { threshold: Number(threshold), window_seconds: Number(windowMin) * 60 }
    : undefined
  const filters = {
    environments: csv(envs),
    levels: csv(levels),
    releases: csv(rels),
  }
  const submit = () => {
    const base = {
      name,
      channel_ids: chIds,
      config,
      filters,
      notify_assignee: assignee,
      notify_watchers: watchers,
      notify_owners: owners,
      escalation_channel_ids: escCh,
    }
    if (rule) {
      update.mutate({
        path: { project, rule_id: rule.id },
        body: {
          ...base,
          ...(throttle
            ? { throttle_seconds: Number(throttle) * 60 }
            : { clear_throttle: true }),
          ...(escAfter
            ? { escalate_after_seconds: Number(escAfter) * 60 }
            : { clear_escalation: true }),
        },
      })
    } else {
      create.mutate({
        path: { project },
        body: {
          ...base,
          trigger,
          throttle_seconds: throttle ? Number(throttle) * 60 : undefined,
          escalate_after_seconds: escAfter ? Number(escAfter) * 60 : undefined,
        },
      })
    }
  }
  const sw = (
    id: string,
    title: string,
    desc: string,
    v: boolean,
    set: (b: boolean) => void
  ) => (
    <Field orientation="horizontal">
      <FieldContent>
        <FieldLabel htmlFor={id}>{title}</FieldLabel>
        <FieldDescription>{desc}</FieldDescription>
      </FieldContent>
      <Switch id={id} checked={v} onCheckedChange={set} />
    </Field>
  )
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{rule ? "Edit rule" : "New alert rule"}</DialogTitle>
          <DialogDescription>Project {project}</DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="ar-name">Name</FieldLabel>
            <Input
              id="ar-name"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="New errors in production"
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="ar-trigger">When</FieldLabel>
            <NativeSelect
              id="ar-trigger"
              value={trigger}
              disabled={rule !== null}
              onChange={(e) => setTrigger(e.target.value)}
            >
              {triggers.map(([v, l]) => (
                <NativeSelectOption key={v} value={v}>
                  {l}
                </NativeSelectOption>
              ))}
            </NativeSelect>
          </Field>
          {needsConfig(trigger) ? (
            <div className="grid grid-cols-2 gap-3">
              <Field>
                <FieldLabel htmlFor="ar-th">
                  {trigger === "user_count" ? "Users" : "Events"}
                </FieldLabel>
                <Input
                  id="ar-th"
                  value={threshold}
                  onChange={(e) => setThreshold(e.target.value)}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor="ar-win">Window (minutes)</FieldLabel>
                <Input
                  id="ar-win"
                  value={windowMin}
                  onChange={(e) => setWindowMin(e.target.value)}
                />
              </Field>
            </div>
          ) : null}
          <FieldSeparator>Only when</FieldSeparator>
          <div className="grid grid-cols-3 gap-3">
            <Field>
              <FieldLabel htmlFor="ar-env">Environments</FieldLabel>
              <Input
                id="ar-env"
                value={envs}
                onChange={(e) => setEnvs(e.target.value)}
                placeholder="production"
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="ar-lvl">Levels</FieldLabel>
              <Input
                id="ar-lvl"
                value={levels}
                onChange={(e) => setLevels(e.target.value)}
                placeholder="error, fatal"
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="ar-rel">Releases</FieldLabel>
              <Input
                id="ar-rel"
                value={rels}
                onChange={(e) => setRels(e.target.value)}
                placeholder="app@2.*"
              />
            </Field>
          </div>
          <FieldDescription>Comma-separated; empty means any.</FieldDescription>
          <FieldSeparator>Tell</FieldSeparator>
          <Field>
            <FieldLabel>Channels</FieldLabel>
            <ChannelPicker
              channels={channels}
              value={chIds}
              onChange={setChIds}
              idp="ch"
            />
          </Field>
          {sw(
            "ar-a",
            "The assignee",
            "Email the person the issue is assigned to.",
            assignee,
            setAssignee
          )}
          {sw(
            "ar-w",
            "Watchers",
            "Everyone watching the issue.",
            watchers,
            setWatchers
          )}
          {sw(
            "ar-o",
            "Owners",
            "People matched by the project's ownership rules.",
            owners,
            setOwners
          )}
          <FieldSeparator>Limits</FieldSeparator>
          <div className="grid grid-cols-2 gap-3">
            <Field>
              <FieldLabel htmlFor="ar-thr">Throttle (minutes)</FieldLabel>
              <Input
                id="ar-thr"
                value={throttle}
                onChange={(e) => setThrottle(e.target.value)}
                placeholder="org default"
              />
              <FieldDescription>
                Max one alert per issue per period.
              </FieldDescription>
            </Field>
            <Field>
              <FieldLabel htmlFor="ar-esc">Escalate after (minutes)</FieldLabel>
              <Input
                id="ar-esc"
                value={escAfter}
                onChange={(e) => setEscAfter(e.target.value)}
                placeholder="never"
              />
              <FieldDescription>If still unresolved.</FieldDescription>
            </Field>
          </div>
          {escAfter ? (
            <Field>
              <FieldLabel>Escalation channels</FieldLabel>
              <ChannelPicker
                channels={channels}
                value={escCh}
                onChange={setEscCh}
                idp="ec"
              />
            </Field>
          ) : null}
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Cancel
          </Button>
          <Button
            disabled={!name || create.isPending || update.isPending}
            onClick={submit}
          >
            Save rule
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function DeliveryStatus({ d }: { d: Pick<Delivery, "status"> }) {
  return (
    <Badge
      variant={
        d.status === "delivered"
          ? "secondary"
          : d.status === "failed"
            ? "destructive"
            : "outline"
      }
    >
      {d.status}
    </Badge>
  )
}

function DeliveriesDialog({
  project,
  rule,
  onClose,
}: {
  project: string
  rule: AlertRule
  onClose: () => void
}) {
  const q = useQuery(
    listAlertRuleDeliveriesOptions({
      path: { project, rule_id: rule.id },
      query: { limit: 30 },
    })
  )
  const rows = q.data?.deliveries ?? []
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>Deliveries · {rule.name}</DialogTitle>
        </DialogHeader>
        {q.isLoading ? (
          <ListSkeleton rows={3} />
        ) : rows.length === 0 ? (
          <p className="text-sm text-muted-foreground">Nothing sent yet.</p>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>When</TableHead>
                <TableHead>Via</TableHead>
                <TableHead>Message</TableHead>
                <TableHead>Status</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((d) => (
                <TableRow key={d.id}>
                  <TableCell className="text-xs">
                    {when(d.created_at)}
                  </TableCell>
                  <TableCell className="capitalize">{d.kind}</TableCell>
                  <TableCell className="max-w-64 truncate">
                    {d.title ?? d.source}
                    {d.last_error ? (
                      <div className="text-xs text-destructive">
                        {d.last_error}
                      </div>
                    ) : null}
                  </TableCell>
                  <TableCell>
                    <DeliveryStatus d={d} />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
        <DialogFooter>
          <Button onClick={onClose}>Close</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
