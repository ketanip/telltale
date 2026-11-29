import * as React from "react"
import { useInfiniteQuery, useMutation, useQuery } from "@tanstack/react-query"
import {
  GlobeIcon,
  HashIcon,
  MailIcon,
  PlusIcon,
  SendIcon,
  Trash2Icon,
} from "lucide-react"

import type { Channel, ChannelField, ChannelKind } from "@/api"
import {
  createChannelMutation,
  deleteChannelMutation,
  listChannelKindsOptions,
  listChannelsOptions,
  listNotificationDeliveriesInfiniteOptions,
  sendChannelTestMutation,
  updateChannelMutation,
} from "@/api/@tanstack/react-query.gen"
import {
  Confirm,
  EmptyNote,
  ListSkeleton,
  ok,
  useRefresh,
  when,
} from "@/components/app/bits"
import { PageHeader } from "@/components/app/page-header"
import { DeliveryStatus } from "@/routes/alerts"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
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
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemMedia,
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
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"

const icons: Record<string, React.ComponentType<{ className?: string }>> = {
  slack: HashIcon,
  email: MailIcon,
  webhook: GlobeIcon,
}
const iconOf = (k: string) => icons[k] ?? SendIcon

function FieldInput({
  f,
  value,
  isSet,
  onChange,
}: {
  f: ChannelField
  value: string
  isSet: boolean
  onChange: (v: string) => void
}) {
  const id = `chf-${f.key}`
  return (
    <Field>
      <FieldLabel htmlFor={id}>
        {f.label}
        {f.required ? null : (
          <span className="text-xs font-normal text-muted-foreground">
            {" "}
            (optional)
          </span>
        )}
        {f.secret ? <Badge variant="outline">secret</Badge> : null}
        {f.secret && isSet ? <Badge variant="secondary">set</Badge> : null}
      </FieldLabel>
      <Input
        id={id}
        type={f.secret ? "password" : f.type === "url" ? "url" : "text"}
        autoComplete="off"
        maxLength={f.max_length || undefined}
        value={value}
        placeholder={
          f.secret && isSet
            ? "Leave empty to keep the current value"
            : f.placeholder
        }
        onChange={(e) => onChange(e.target.value)}
      />
      {f.help || f.type === "emails" ? (
        <FieldDescription>
          {f.help}
          {f.type === "emails" ? " Comma-separated addresses." : ""}
        </FieldDescription>
      ) : null}
    </Field>
  )
}

function ChannelDialog({
  kinds,
  channel,
  onClose,
}: {
  kinds: ChannelKind[]
  channel: Channel | null
  onClose: () => void
}) {
  const refresh = useRefresh()
  const [kind, setKind] = React.useState(channel?.kind ?? kinds[0]?.kind ?? "")
  const [name, setName] = React.useState(channel?.name ?? "")
  const [vals, setVals] = React.useState<Record<string, string>>(
    channel?.settings ?? {}
  )
  const def = kinds.find((k) => k.kind === kind)
  const fields = def?.fields ?? []
  const done = () => {
    ok(channel ? "Channel saved" : "Channel added")
    refresh()
    onClose()
  }
  const create = useMutation({ ...createChannelMutation(), onSuccess: done })
  const update = useMutation({ ...updateChannelMutation(), onSuccess: done })
  const settings = Object.fromEntries(
    fields
      .map((f) => [f.key, vals[f.key] ?? ""] as const)
      .filter(([, v]) => v !== "")
  )
  const missing = fields.some(
    (f) =>
      f.required &&
      !(vals[f.key] ?? "") &&
      !(f.secret && channel?.secrets_set[f.key])
  )
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>
            {channel ? `Edit ${channel.name}` : "Add a notification channel"}
          </DialogTitle>
          <DialogDescription>
            The form is generated from the channel type&apos;s config schema.
          </DialogDescription>
        </DialogHeader>
        <FieldGroup>
          {!channel ? (
            <Field>
              <FieldLabel>Type</FieldLabel>
              <ToggleGroup
                variant="outline"
                value={[kind]}
                onValueChange={(v) => {
                  if (v[0]) {
                    setKind(v[0])
                    setVals({})
                  }
                }}
              >
                {kinds.map((k) => {
                  const Icon = iconOf(k.kind)
                  return (
                    <ToggleGroupItem key={k.kind} value={k.kind}>
                      <Icon /> {k.label}
                    </ToggleGroupItem>
                  )
                })}
              </ToggleGroup>
              {def ? (
                <FieldDescription>{def.description}</FieldDescription>
              ) : null}
            </Field>
          ) : null}
          <Field>
            <FieldLabel htmlFor="ch-name">Name</FieldLabel>
            <Input
              id="ch-name"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="on-call"
            />
          </Field>
          {fields.map((f) => (
            <FieldInput
              key={`${kind}-${f.key}`}
              f={f}
              value={vals[f.key] ?? ""}
              isSet={!!channel?.secrets_set[f.key]}
              onChange={(v) => setVals((s) => ({ ...s, [f.key]: v }))}
            />
          ))}
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Cancel
          </Button>
          <Button
            disabled={!name || missing || create.isPending || update.isPending}
            onClick={() =>
              channel
                ? update.mutate({
                    path: { channel_id: channel.id },
                    body: { name, settings },
                  })
                : create.mutate({ body: { kind, name, settings } })
            }
          >
            Save channel
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function Deliveries({ channels }: { channels: Channel[] }) {
  const [channel, setChannel] = React.useState("")
  const [status, setStatus] = React.useState("")
  const q = useInfiniteQuery({
    ...listNotificationDeliveriesInfiniteOptions({
      query: {
        channel_id: channel ? Number(channel) : undefined,
        status: (status || undefined) as
          "pending" | "delivered" | "failed" | "skipped" | undefined,
        limit: 25,
      },
    }),
    initialPageParam: "",
    getNextPageParam: (last) => last.next_cursor || undefined,
  })
  const rows = q.data?.pages.flatMap((p) => p.deliveries ?? []) ?? []
  return (
    <div className="grid gap-3">
      <div className="flex flex-wrap gap-2">
        <NativeSelect
          value={channel}
          onChange={(e) => setChannel(e.target.value)}
        >
          <NativeSelectOption value="">Any channel</NativeSelectOption>
          {channels.map((c) => (
            <NativeSelectOption key={c.id} value={String(c.id)}>
              {c.name}
            </NativeSelectOption>
          ))}
        </NativeSelect>
        <NativeSelect
          value={status}
          onChange={(e) => setStatus(e.target.value)}
        >
          <NativeSelectOption value="">Any status</NativeSelectOption>
          {["pending", "delivered", "failed", "skipped"].map((s) => (
            <NativeSelectOption key={s}>{s}</NativeSelectOption>
          ))}
        </NativeSelect>
      </div>
      {q.isLoading ? (
        <ListSkeleton />
      ) : rows.length === 0 ? (
        <EmptyNote title="No deliveries match" />
      ) : (
        <div className="border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>When</TableHead>
                <TableHead>Channel</TableHead>
                <TableHead>Source</TableHead>
                <TableHead>Message</TableHead>
                <TableHead>Attempts</TableHead>
                <TableHead>Status</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((d) => (
                <TableRow key={d.id}>
                  <TableCell className="text-xs">
                    {when(d.created_at)}
                  </TableCell>
                  <TableCell>
                    {channels.find((c) => c.id === d.channel_id)?.name ??
                      d.kind}
                  </TableCell>
                  <TableCell>
                    <Badge variant="outline">{d.source}</Badge>
                  </TableCell>
                  <TableCell className="max-w-72 truncate">
                    {d.title ?? "—"}
                    {d.last_error ? (
                      <div className="truncate text-xs text-destructive">
                        {d.last_error}
                      </div>
                    ) : null}
                  </TableCell>
                  <TableCell className="tabular-nums">
                    {d.attempts}
                    {d.response_code ? ` · ${d.response_code}` : ""}
                  </TableCell>
                  <TableCell>
                    <DeliveryStatus d={d} />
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
    </div>
  )
}

export function ChannelsPage() {
  const refresh = useRefresh()
  const kinds = useQuery(listChannelKindsOptions())
  const list = useQuery(listChannelsOptions())
  const channels = list.data?.channels ?? []
  const [edit, setEdit] = React.useState<Channel | "new" | null>(null)
  const [del, setDel] = React.useState<Channel | null>(null)
  const [tab, setTab] = React.useState("channels")
  const toggle = useMutation({ ...updateChannelMutation(), onSuccess: refresh })
  const remove = useMutation({
    ...deleteChannelMutation(),
    onSuccess: () => {
      ok("Channel deleted")
      refresh()
    },
  })
  const test = useMutation({
    ...sendChannelTestMutation(),
    onSuccess: () => {
      ok("Test queued", "See the delivery log for the result.")
      refresh()
    },
  })
  const kindLabel = (k: string) =>
    kinds.data?.kinds?.find((x) => x.kind === k)?.label ?? k
  return (
    <>
      <PageHeader
        title="Notification channels"
        description="Where alerts and the weekly digest are delivered."
      >
        <Button size="sm" disabled={!kinds.data} onClick={() => setEdit("new")}>
          <PlusIcon /> Add channel
        </Button>
      </PageHeader>
      <Tabs value={tab} onValueChange={(v) => setTab(String(v))}>
        <TabsList>
          <TabsTrigger value="channels">Channels</TabsTrigger>
          <TabsTrigger value="deliveries">Delivery log</TabsTrigger>
        </TabsList>
        <TabsContent value="channels" className="pt-3">
          {list.isLoading ? (
            <ListSkeleton />
          ) : channels.length === 0 ? (
            <EmptyNote
              title="No channels yet"
              description="Add Slack, email, a webhook or Telegram."
            />
          ) : (
            <ItemGroup className="gap-3">
              {channels.map((c) => {
                const Icon = iconOf(c.kind)
                const target = Object.entries(c.settings)
                  .map(([k, v]) => `${k}: ${v}`)
                  .join(" · ")
                return (
                  <Item key={c.id} variant="outline">
                    <ItemMedia variant="icon">
                      <Icon />
                    </ItemMedia>
                    <ItemContent>
                      <ItemTitle>
                        {c.name}{" "}
                        <Badge variant="outline">{kindLabel(c.kind)}</Badge>
                      </ItemTitle>
                      <ItemDescription>
                        {target || "No settings"}
                      </ItemDescription>
                    </ItemContent>
                    <ItemActions>
                      <Button
                        variant="outline"
                        size="sm"
                        disabled={test.isPending}
                        onClick={() =>
                          test.mutate({ path: { channel_id: c.id } })
                        }
                      >
                        <SendIcon /> Send test
                      </Button>
                      <Button
                        variant="ghost"
                        size="sm"
                        onClick={() => setEdit(c)}
                      >
                        Edit
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={`Delete ${c.name}`}
                        onClick={() => setDel(c)}
                      >
                        <Trash2Icon />
                      </Button>
                      <Switch
                        checked={c.enabled}
                        aria-label={`Enable ${c.name}`}
                        onCheckedChange={(v) =>
                          toggle.mutate({
                            path: { channel_id: c.id },
                            body: { enabled: v },
                          })
                        }
                      />
                    </ItemActions>
                  </Item>
                )
              })}
            </ItemGroup>
          )}
        </TabsContent>
        <TabsContent value="deliveries" className="pt-3">
          <Deliveries channels={channels} />
        </TabsContent>
      </Tabs>
      {edit && kinds.data ? (
        <ChannelDialog
          kinds={kinds.data.kinds ?? []}
          channel={edit === "new" ? null : edit}
          onClose={() => setEdit(null)}
        />
      ) : null}
      <Confirm
        open={del !== null}
        onOpenChange={(o) => !o && setDel(null)}
        title={`Delete "${del?.name}"?`}
        description="Alert rules using it stop notifying through it."
        destructive
        confirmLabel="Delete"
        onConfirm={() => del && remove.mutate({ path: { channel_id: del.id } })}
      />
    </>
  )
}
