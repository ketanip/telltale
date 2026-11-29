import * as React from "react"
import { GlobeIcon, HashIcon, MailIcon, PlusIcon, SendIcon } from "lucide-react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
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
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { PageHeader } from "../bits"
import { channels, type ChannelKind } from "../data"

const icons: Record<
  ChannelKind,
  React.ComponentType<{ className?: string }>
> = {
  slack: HashIcon,
  email: MailIcon,
  webhook: GlobeIcon,
  telegram: SendIcon,
}

// What each adapter's config schema would describe; the real UI renders this from the API.
const schemas: Record<
  ChannelKind,
  { name: string; label: string; secret?: boolean; hint: string }[]
> = {
  telegram: [
    {
      name: "bot_token",
      label: "Bot token",
      secret: true,
      hint: "From @BotFather. Stored encrypted; never shown again.",
    },
    {
      name: "chat_id",
      label: "Chat ID",
      hint: "A user, group or channel id, e.g. -1001234567890.",
    },
  ],
  slack: [
    {
      name: "webhook_url",
      label: "Incoming webhook URL",
      secret: true,
      hint: "Slack app → Incoming Webhooks.",
    },
    {
      name: "channel",
      label: "Channel (optional)",
      hint: "Overrides the webhook's default channel.",
    },
  ],
  email: [
    { name: "to", label: "Recipients", hint: "Comma-separated addresses." },
    {
      name: "subject_prefix",
      label: "Subject prefix",
      hint: "e.g. [Telltale]",
    },
  ],
  webhook: [
    {
      name: "url",
      label: "URL",
      hint: "Receives a JSON POST for every alert.",
    },
    {
      name: "secret",
      label: "Signing secret",
      secret: true,
      hint: "Used for the X-Telltale-Signature HMAC-SHA256 header.",
    },
  ],
}

function NewChannelDialog() {
  const [kind, setKind] = React.useState<ChannelKind>("telegram")
  return (
    <Dialog>
      <DialogTrigger render={<Button size="sm" />}>
        <PlusIcon /> Add channel
      </DialogTrigger>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Add a notification channel</DialogTitle>
          <DialogDescription>
            The form below is generated from the channel's config schema.
          </DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <Field>
            <FieldLabel>Type</FieldLabel>
            <ToggleGroup
              variant="outline"
              value={[kind]}
              onValueChange={(v) => v[0] && setKind(v[0] as ChannelKind)}
            >
              {(Object.keys(icons) as ChannelKind[]).map((k) => {
                const Icon = icons[k]
                return (
                  <ToggleGroupItem key={k} value={k} className="capitalize">
                    <Icon /> {k}
                  </ToggleGroupItem>
                )
              })}
            </ToggleGroup>
          </Field>
          <Field>
            <FieldLabel htmlFor="ch-name">Name</FieldLabel>
            <Input id="ch-name" placeholder="on-call" />
          </Field>
          {schemas[kind].map((f) => (
            <Field key={f.name}>
              <FieldLabel htmlFor={f.name}>
                {f.label}{" "}
                {f.secret ? <Badge variant="outline">secret</Badge> : null}
              </FieldLabel>
              <Input id={f.name} type={f.secret ? "password" : "text"} />
              <FieldDescription>{f.hint}</FieldDescription>
            </Field>
          ))}
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline">
            <SendIcon /> Send test
          </Button>
          <Button>Save channel</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function ChannelsScreen() {
  return (
    <>
      <PageHeader
        title="Notification channels"
        description="Where alerts and the weekly digest are delivered."
      >
        <NewChannelDialog />
      </PageHeader>
      <ItemGroup className="gap-3">
        {channels.map((c) => {
          const Icon = icons[c.kind]
          return (
            <Item key={c.name} variant="outline">
              <ItemMedia variant="icon">
                <Icon />
              </ItemMedia>
              <ItemContent>
                <ItemTitle>
                  {c.name}{" "}
                  <Badge variant="outline" className="capitalize">
                    {c.kind}
                  </Badge>
                </ItemTitle>
                <ItemDescription>
                  {c.target} · last sent {c.lastSent}
                </ItemDescription>
              </ItemContent>
              <ItemActions>
                <Badge
                  variant={c.status === "ok" ? "secondary" : "destructive"}
                >
                  {c.status}
                </Badge>
                <Button variant="outline" size="sm">
                  <SendIcon /> Send test
                </Button>
                <Button variant="ghost" size="sm">
                  Delivery log
                </Button>
              </ItemActions>
            </Item>
          )
        })}
      </ItemGroup>
    </>
  )
}
