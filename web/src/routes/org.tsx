import * as React from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import {
  ImageUpIcon,
  InfoIcon,
  Trash2Icon,
  TriangleAlertIcon,
} from "lucide-react"

import type { Branding, Colours, Org } from "@/api"
import {
  deleteBrandingAssetMutation,
  getBrandingOptions,
  getOrgOptions,
  updateBrandingMutation,
  updateOrgMutation,
  uploadBrandingAssetMutation,
} from "@/api/@tanstack/react-query.gen"
import { EmptyNote, ListSkeleton, ok, useRefresh } from "@/components/app/bits"
import { PageHeader } from "@/components/app/page-header"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
import { Separator } from "@/components/ui/separator"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { useIsAdmin } from "@/lib/auth"

const zones = [
  "UTC",
  "Asia/Kolkata",
  "Europe/London",
  "Europe/Berlin",
  "America/New_York",
  "America/Los_Angeles",
  "Asia/Singapore",
  "Australia/Sydney",
]

function Opt({ value, label }: { value: number; label: string }) {
  return <NativeSelectOption value={String(value)}>{label}</NativeSelectOption>
}

function withCurrent(list: [number, string][], v: number, unit: string) {
  return list.some(([n]) => n === v)
    ? list
    : [...list, [v, `${v} ${unit}`] as [number, string]]
}

function GeneralCard({ org }: { org: Org }) {
  const refresh = useRefresh()
  const [name, setName] = React.useState(org.name)
  const [slug, setSlug] = React.useState(org.slug)
  const [tz, setTz] = React.useState(org.timezone)
  const [events, setEvents] = React.useState(org.event_retention_days)
  const [activity, setActivity] = React.useState(org.activity_retention_days)
  const [throttle, setThrottle] = React.useState(org.alert_throttle_seconds)
  const [tfa, setTfa] = React.useState(org.require_2fa)
  const save = useMutation({
    ...updateOrgMutation(),
    onSuccess: () => {
      ok("Organisation saved")
      refresh()
    },
  })
  const evOpts = withCurrent(
    [
      [7, "7 days"],
      [30, "30 days"],
      [90, "90 days"],
      [365, "1 year"],
    ],
    events,
    "days"
  )
  const acOpts = withCurrent(
    [
      [0, "Forever (default)"],
      [365, "1 year"],
      [730, "2 years"],
    ],
    activity,
    "days"
  )
  const thOpts = withCurrent(
    [
      [300, "1 alert per 5 minutes"],
      [900, "1 alert per 15 minutes"],
      [3600, "1 alert per hour"],
    ],
    throttle,
    "seconds"
  )
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle>General</CardTitle>
        <CardDescription>
          Name, URL and defaults for the whole install.
        </CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="org-name">Name</FieldLabel>
            <Input
              id="org-name"
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="org-slug">Slug</FieldLabel>
            <Input
              id="org-slug"
              value={slug}
              onChange={(e) => setSlug(e.target.value)}
            />
            {slug !== org.slug ? (
              <Alert>
                <TriangleAlertIcon />
                <AlertTitle>Changing the slug affects sentry-cli</AlertTitle>
                <AlertDescription>
                  sentry-cli configs use the slug as the organisation. The old
                  slug keeps working as an alias, but update your configs when
                  you can.
                </AlertDescription>
              </Alert>
            ) : null}
          </Field>
          <Field>
            <FieldLabel htmlFor="org-url">Public URL</FieldLabel>
            <Input id="org-url" readOnly disabled value={org.url} />
            <FieldDescription className="flex items-center gap-1">
              <InfoIcon className="size-3.5" /> Set in{" "}
              <Badge variant="outline">telltale.yml</Badge>. DSNs, MCP URL and
              notification links are built from it.
            </FieldDescription>
          </Field>
          <Field>
            <FieldLabel htmlFor="org-tz">Timezone</FieldLabel>
            <NativeSelect
              id="org-tz"
              value={tz}
              onChange={(e) => setTz(e.target.value)}
            >
              {[...new Set([org.timezone, ...zones])].map((z) => (
                <NativeSelectOption key={z} value={z}>
                  {z}
                </NativeSelectOption>
              ))}
            </NativeSelect>
            <FieldDescription>
              Used for digests and monitor schedules.
            </FieldDescription>
          </Field>
          <Field>
            <FieldLabel htmlFor="ret-events">Event retention</FieldLabel>
            <NativeSelect
              id="ret-events"
              value={String(events)}
              onChange={(e) => setEvents(Number(e.target.value))}
            >
              {evOpts.map(([v, l]) => (
                <Opt key={v} value={v} label={l} />
              ))}
            </NativeSelect>
            <FieldDescription>
              Events are deleted after this long. Issues are kept forever. The
              data mode may set a maximum.
            </FieldDescription>
          </Field>
          <Field>
            <FieldLabel htmlFor="ret-activity">
              Activity-log retention
            </FieldLabel>
            <NativeSelect
              id="ret-activity"
              value={String(activity)}
              onChange={(e) => setActivity(Number(e.target.value))}
            >
              {acOpts.map(([v, l]) => (
                <Opt key={v} value={v} label={l} />
              ))}
            </NativeSelect>
          </Field>
          <Field>
            <FieldLabel htmlFor="throttle">Default alert throttle</FieldLabel>
            <NativeSelect
              id="throttle"
              value={String(throttle)}
              onChange={(e) => setThrottle(Number(e.target.value))}
            >
              {thOpts.map(([v, l]) => (
                <Opt key={v} value={v} label={l} />
              ))}
            </NativeSelect>
          </Field>
          <Field orientation="horizontal">
            <FieldContent>
              <FieldLabel htmlFor="org-2fa">
                Require two-factor for everyone
              </FieldLabel>
              <FieldDescription>
                {org.require_2fa_by_config
                  ? "Required by the data mode in telltale.yml; it cannot be turned off here."
                  : "Members without 2FA must set it up at next sign-in."}
              </FieldDescription>
            </FieldContent>
            <Switch
              id="org-2fa"
              checked={tfa || org.require_2fa_by_config}
              disabled={org.require_2fa_by_config}
              onCheckedChange={setTfa}
            />
          </Field>
        </FieldGroup>
      </CardContent>
      <Separator />
      <CardFooter className="justify-end gap-2">
        <span className="mr-auto text-xs text-muted-foreground">
          Needs re-authentication
        </span>
        <Button
          disabled={!name || !slug || save.isPending}
          onClick={() =>
            save.mutate({
              body: {
                name,
                slug,
                timezone: tz,
                event_retention_days: events,
                activity_retention_days: activity,
                alert_throttle_seconds: throttle,
                require_2fa: tfa,
              },
            })
          }
        >
          Save changes
        </Button>
      </CardFooter>
    </Card>
  )
}

type Kind = "logo_light" | "logo_dark" | "favicon"

function AssetTile({
  b,
  kind,
  label,
}: {
  b: Branding
  kind: Kind
  label: string
}) {
  const refresh = useRefresh()
  const input = React.useRef<HTMLInputElement>(null)
  const asset = b.assets?.find((a) => a.kind === kind)
  const upload = useMutation({
    ...uploadBrandingAssetMutation(),
    onSuccess: () => {
      ok(`${label} uploaded`)
      refresh()
    },
  })
  const del = useMutation({
    ...deleteBrandingAssetMutation(),
    onSuccess: () => {
      ok(`${label} removed`)
      refresh()
    },
  })
  return (
    <div className="grid gap-1.5">
      <span className="text-xs text-muted-foreground">{label}</span>
      <div
        className={`flex h-24 items-center justify-center border ${kind === "logo_dark" ? "bg-neutral-900" : kind === "logo_light" ? "bg-white" : "bg-muted"}`}
      >
        {asset ? (
          <img
            src={asset.url}
            alt={label}
            className="max-h-16 max-w-full object-contain"
          />
        ) : (
          <span className="text-xs text-muted-foreground">Default</span>
        )}
      </div>
      <div className="flex gap-1">
        <input
          ref={input}
          type="file"
          accept="image/png,image/jpeg,image/svg+xml,image/webp,image/x-icon,image/vnd.microsoft.icon"
          className="hidden"
          onChange={(e) => {
            const f = e.target.files?.[0]
            if (f) upload.mutate({ path: { kind }, body: f })
            e.target.value = ""
          }}
        />
        <Button
          variant="outline"
          size="xs"
          disabled={upload.isPending}
          onClick={() => input.current?.click()}
        >
          <ImageUpIcon /> Upload
        </Button>
        {asset ? (
          <Button
            variant="ghost"
            size="xs"
            disabled={del.isPending}
            onClick={() => del.mutate({ path: { kind } })}
          >
            <Trash2Icon /> Delete
          </Button>
        ) : null}
      </div>
    </div>
  )
}

function ColorField({
  id,
  label,
  value,
  onChange,
}: {
  id: string
  label: string
  value: string
  onChange: (v: string) => void
}) {
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <div className="flex items-center gap-2">
        <Input
          id={id}
          type="color"
          value={/^#[0-9a-f]{6}$/i.test(value) ? value : "#000000"}
          onChange={(e) => onChange(e.target.value)}
          className="h-8 w-12 p-1"
        />
        <Input
          aria-label={`${label} hex`}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          className="w-28 font-mono"
        />
      </div>
    </Field>
  )
}

function BrandingCard({ b }: { b: Branding }) {
  const refresh = useRefresh()
  const [name, setName] = React.useState(b.app_name)
  const [text, setText] = React.useState(b.sign_in_text ?? "")
  const [c, setC] = React.useState<Colours>(b.colours)
  const save = useMutation({
    ...updateBrandingMutation(),
    onSuccess: () => {
      ok("Branding saved")
      refresh()
    },
  })
  const set = (k: keyof Colours) => (v: string) =>
    setC((s) => ({ ...s, [k]: v }))
  const contrast = (field: string) => b.contrast?.find((x) => x.field === field)
  const badge = (...fields: string[]) => {
    const rows = fields.map(contrast).filter(Boolean)
    if (rows.length === 0) return null
    const bad = rows.some((r) => !r!.text_ok)
    return (
      <Badge variant={bad ? "destructive" : "secondary"}>
        {bad ? "low contrast" : "contrast OK"} (
        {rows.map((r) => `${r!.ratio.toFixed(1)}:1`).join(", ")})
      </Badge>
    )
  }
  const primary = c.primary_light || "#0f766e"
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle>Branding</CardTitle>
        <CardDescription>
          Your name, logo and colours on the sign-in page, the sidebar and
          notifications. Stored on this server.
        </CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <div className="grid grid-cols-3 gap-3">
            <AssetTile b={b} kind="logo_light" label="Logo (light theme)" />
            <AssetTile b={b} kind="logo_dark" label="Logo (dark theme)" />
            <AssetTile b={b} kind="favicon" label="Favicon" />
          </div>
          <Field>
            <FieldLabel htmlFor="brand-name">App name</FieldLabel>
            <Input
              id="brand-name"
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
            <FieldDescription>
              Shown in the browser tab, sidebar and emails.
            </FieldDescription>
          </Field>
          <div className="grid grid-cols-2 gap-4">
            <div className="grid gap-3 border bg-white p-3 text-neutral-900">
              <span className="text-xs font-medium">Light theme</span>
              <ColorField
                id="c-l-p"
                label="Primary"
                value={c.primary_light ?? ""}
                onChange={set("primary_light")}
              />
              <ColorField
                id="c-l-a"
                label="Accent"
                value={c.accent_light ?? ""}
                onChange={set("accent_light")}
              />
              <div className="flex flex-wrap items-center gap-2">
                <div
                  className="h-6 w-16"
                  style={{ background: c.primary_light }}
                />
                <div
                  className="h-6 w-16"
                  style={{ background: c.accent_light }}
                />
                {badge("primary_light", "accent_light")}
              </div>
            </div>
            <div className="grid gap-3 border bg-neutral-900 p-3 text-white">
              <span className="text-xs font-medium">Dark theme</span>
              <ColorField
                id="c-d-p"
                label="Primary"
                value={c.primary_dark ?? ""}
                onChange={set("primary_dark")}
              />
              <ColorField
                id="c-d-a"
                label="Accent"
                value={c.accent_dark ?? ""}
                onChange={set("accent_dark")}
              />
              <div className="flex flex-wrap items-center gap-2">
                <div
                  className="h-6 w-16"
                  style={{ background: c.primary_dark }}
                />
                <div
                  className="h-6 w-16"
                  style={{ background: c.accent_dark }}
                />
                {badge("primary_dark", "accent_dark")}
              </div>
            </div>
          </div>
          <Field>
            <FieldLabel htmlFor="brand-text">Sign-in page text</FieldLabel>
            <Textarea
              id="brand-text"
              value={text}
              onChange={(e) => setText(e.target.value)}
              rows={2}
              maxLength={280}
            />
            <FieldDescription>
              Shown under &quot;Sign in&quot;. Plain text, up to 280 characters.
            </FieldDescription>
          </Field>
          <div className="border bg-white p-3 text-neutral-900">
            <div className="mb-2 text-[10px] text-neutral-500 uppercase">
              Email preview
            </div>
            <div
              className="flex items-center gap-2 border-b-2 pb-2"
              style={{ borderColor: primary }}
            >
              <span className="text-sm font-semibold">{name}</span>
            </div>
            <p className="pt-2 text-xs">
              New issue in my-project: TypeError in applyDiscount
            </p>
            <div
              className="mt-2 w-fit px-2 py-1 text-xs text-white"
              style={{ background: primary }}
            >
              View issue
            </div>
          </div>
        </FieldGroup>
      </CardContent>
      <Separator />
      <CardFooter className="justify-end gap-2">
        <span className="mr-auto text-xs text-muted-foreground">
          Needs re-authentication
        </span>
        <Button
          variant="outline"
          onClick={() => {
            setName(b.app_name)
            setText(b.sign_in_text ?? "")
            setC(b.colours)
          }}
        >
          Reset
        </Button>
        <Button
          disabled={!name || save.isPending}
          onClick={() =>
            save.mutate({
              body: { app_name: name, sign_in_text: text, colours: c },
            })
          }
        >
          Save branding
        </Button>
      </CardFooter>
    </Card>
  )
}

export function OrgPage() {
  const isAdmin = useIsAdmin()
  const org = useQuery({ ...getOrgOptions(), enabled: isAdmin })
  const branding = useQuery({ ...getBrandingOptions(), enabled: isAdmin })
  if (!isAdmin)
    return (
      <>
        <PageHeader title="Organisation" />
        <EmptyNote title="Admins only" />
      </>
    )
  return (
    <>
      <PageHeader
        title="Organisation"
        description="Name, URL, defaults and branding for the whole install. Admins only."
      >
        <Badge variant="outline">admin</Badge>
      </PageHeader>
      <div className="grid max-w-3xl gap-4">
        {org.isLoading ? (
          <ListSkeleton />
        ) : org.data ? (
          <GeneralCard key={org.data.updated_at} org={org.data} />
        ) : null}
        {branding.data ? (
          <BrandingCard
            key={JSON.stringify([
              branding.data.colours,
              branding.data.app_name,
              branding.data.sign_in_text,
            ])}
            b={branding.data}
          />
        ) : null}
      </div>
    </>
  )
}
