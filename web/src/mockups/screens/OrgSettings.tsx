import * as React from "react"
import {
  ActivityIcon,
  ImageUpIcon,
  InfoIcon,
  TriangleAlertIcon,
} from "lucide-react"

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
import { PageHeader } from "../bits"
import { ReauthButton } from "../Reauth"

function LogoTile({ label, dark }: { label: string; dark?: boolean }) {
  return (
    <div className="grid gap-1.5">
      <span className="text-xs text-muted-foreground">{label}</span>
      <div
        className={`flex h-24 items-center justify-center gap-2 border ${dark ? "bg-neutral-900 text-white" : "bg-white text-neutral-900"}`}
      >
        <ActivityIcon className="size-6" />
        <span className="font-semibold">Telltale</span>
      </div>
      <Button variant="outline" size="xs" className="w-fit">
        <ImageUpIcon /> Upload {dark ? "dark" : "light"} logo
      </Button>
    </div>
  )
}

function ColorField({
  id,
  label,
  value,
}: {
  id: string
  label: string
  value: string
}) {
  const [v, setV] = React.useState(value)
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <div className="flex items-center gap-2">
        <Input
          id={id}
          type="color"
          value={v}
          onChange={(e) => setV(e.target.value)}
          className="h-8 w-12 p-1"
        />
        <Input
          aria-label={`${label} hex`}
          value={v}
          onChange={(e) => setV(e.target.value)}
          className="w-28 font-mono"
        />
      </div>
    </Field>
  )
}

function BrandingCard() {
  const [text, setText] = React.useState(
    "Internal use only — activity is logged."
  )
  const [notify, setNotify] = React.useState(true)
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle>Branding</CardTitle>
        <CardDescription>
          Your name, logo and colours on the sign-in page, the sidebar and
          notifications. Stored on this server (no external storage).
        </CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <div className="grid grid-cols-3 gap-3">
            <LogoTile label="Logo (light theme)" />
            <LogoTile label="Logo (dark theme)" dark />
            <div className="grid gap-1.5">
              <span className="text-xs text-muted-foreground">Favicon</span>
              <div className="flex h-24 items-center justify-center border bg-muted">
                <div className="flex size-8 items-center justify-center bg-primary text-primary-foreground">
                  <ActivityIcon className="size-4" />
                </div>
              </div>
              <Button variant="outline" size="xs" className="w-fit">
                <ImageUpIcon /> Upload favicon
              </Button>
            </div>
          </div>
          <Field>
            <FieldLabel htmlFor="brand-name">App name</FieldLabel>
            <Input id="brand-name" defaultValue="Telltale" />
            <FieldDescription>
              Shown in the browser tab, sidebar and emails.
            </FieldDescription>
          </Field>
          <div className="grid grid-cols-2 gap-4">
            <div className="grid gap-3 border bg-white p-3 text-neutral-900">
              <span className="text-xs font-medium">Light theme</span>
              <ColorField id="c-l-p" label="Primary" value="#0f766e" />
              <ColorField id="c-l-a" label="Accent" value="#f59e0b" />
              <div className="flex items-center gap-2">
                <div className="h-6 w-16 bg-[#0f766e]" />
                <div className="h-6 w-16 bg-[#f59e0b]" />
                <Badge variant="secondary">contrast OK (7.2:1)</Badge>
              </div>
            </div>
            <div className="grid gap-3 border bg-neutral-900 p-3 text-white">
              <span className="text-xs font-medium">Dark theme</span>
              <ColorField id="c-d-p" label="Primary" value="#5eead4" />
              <ColorField id="c-d-a" label="Accent" value="#fbbf24" />
              <div className="flex items-center gap-2">
                <div className="h-6 w-16 bg-[#5eead4]" />
                <div className="h-6 w-16 bg-[#fbbf24]" />
                <Badge variant="secondary">contrast OK (9.4:1)</Badge>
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
            />
            <FieldDescription>
              Shown under &quot;Sign in&quot;. Plain text, up to 280 characters.
              Good for a usage or legal notice.
            </FieldDescription>
          </Field>
          <Field orientation="horizontal">
            <FieldContent>
              <FieldLabel htmlFor="brand-notify">
                Branded notifications
              </FieldLabel>
              <FieldDescription>
                Use the name, logo and primary colour in emails and Slack
                messages.
              </FieldDescription>
            </FieldContent>
            <Switch
              id="brand-notify"
              checked={notify}
              onCheckedChange={setNotify}
            />
          </Field>
          {notify ? (
            <div className="grid grid-cols-2 gap-3">
              <div className="border bg-white p-3 text-neutral-900">
                <div className="mb-2 text-[10px] text-neutral-500 uppercase">
                  Email preview
                </div>
                <div className="flex items-center gap-2 border-b-2 border-[#0f766e] pb-2">
                  <ActivityIcon className="size-4 text-[#0f766e]" />
                  <span className="text-sm font-semibold">Telltale</span>
                </div>
                <p className="pt-2 text-xs">
                  New issue in checkout-web: TypeError in applyDiscount
                </p>
                <div className="mt-2 w-fit bg-[#0f766e] px-2 py-1 text-xs text-white">
                  View issue
                </div>
              </div>
              <div className="border bg-white p-3 text-neutral-900">
                <div className="mb-2 text-[10px] text-neutral-500 uppercase">
                  Slack preview
                </div>
                <div className="flex gap-2">
                  <div className="flex size-7 shrink-0 items-center justify-center bg-[#0f766e] text-white">
                    <ActivityIcon className="size-4" />
                  </div>
                  <div className="text-xs">
                    <span className="font-semibold">Telltale</span>
                    <div className="mt-1 border-l-4 border-[#0f766e] pl-2">
                      New issue in checkout-web
                      <div className="text-neutral-500">
                        TypeError in applyDiscount
                      </div>
                    </div>
                  </div>
                </div>
              </div>
            </div>
          ) : null}
        </FieldGroup>
      </CardContent>
      <Separator />
      <CardFooter className="justify-end gap-2">
        <Button variant="outline">Reset to default</Button>
        <ReauthButton action="save branding">Save branding</ReauthButton>
      </CardFooter>
    </Card>
  )
}

export function OrgSettingsScreen() {
  return (
    <>
      <PageHeader
        title="Organisation"
        description="Name, URL and defaults for the whole install. Admins only."
      >
        <Badge variant="outline">admin</Badge>
      </PageHeader>

      <div className="grid max-w-3xl gap-4">
        <Card size="sm">
          <CardHeader>
            <CardTitle>General</CardTitle>
            <CardDescription>
              Shown in the sidebar, notifications and digests.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              <Field>
                <FieldLabel htmlFor="org-name">Name</FieldLabel>
                <Input id="org-name" defaultValue="Example Org" />
              </Field>
              <Field>
                <FieldLabel htmlFor="org-slug">Slug</FieldLabel>
                <Input id="org-slug" defaultValue="example-org" />
                <Alert>
                  <TriangleAlertIcon />
                  <AlertTitle>Changing the slug affects sentry-cli</AlertTitle>
                  <AlertDescription>
                    sentry-cli configs use the slug as the organisation. The old
                    slug keeps working as an alias, but update your configs when
                    you can.
                  </AlertDescription>
                </Alert>
              </Field>
              <Field>
                <FieldLabel htmlFor="org-url">Public URL</FieldLabel>
                <Input
                  id="org-url"
                  readOnly
                  disabled
                  defaultValue="https://telltale.example.com"
                />
                <FieldDescription className="flex items-center gap-1">
                  <InfoIcon className="size-3.5" /> Set in{" "}
                  <Badge variant="outline">telltale.yml</Badge>. DSNs, MCP URL
                  and notification links are built from it.
                </FieldDescription>
              </Field>
              <Field>
                <FieldLabel htmlFor="org-tz">Timezone</FieldLabel>
                <NativeSelect id="org-tz" defaultValue="Asia/Kolkata">
                  <NativeSelectOption value="UTC">UTC</NativeSelectOption>
                  <NativeSelectOption value="Asia/Kolkata">
                    Asia/Kolkata (IST)
                  </NativeSelectOption>
                  <NativeSelectOption value="Europe/Berlin">
                    Europe/Berlin
                  </NativeSelectOption>
                  <NativeSelectOption value="America/New_York">
                    America/New_York
                  </NativeSelectOption>
                </NativeSelect>
                <FieldDescription>
                  Used for digests, quiet hours and the date range of the
                  activity log.
                </FieldDescription>
              </Field>
            </FieldGroup>
          </CardContent>
        </Card>

        <BrandingCard />

        <Card size="sm">
          <CardHeader>
            <CardTitle>Defaults</CardTitle>
            <CardDescription>
              New projects and alert rules start with these. Each can be
              overridden per project.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              <Field>
                <FieldLabel htmlFor="ret-events">
                  Default event retention
                </FieldLabel>
                <NativeSelect id="ret-events" defaultValue="30">
                  <NativeSelectOption value="7">7 days</NativeSelectOption>
                  <NativeSelectOption value="30">30 days</NativeSelectOption>
                  <NativeSelectOption value="90">90 days</NativeSelectOption>
                  <NativeSelectOption value="365">1 year</NativeSelectOption>
                </NativeSelect>
                <FieldDescription>
                  Events are deleted after this long. Issues are kept forever.
                </FieldDescription>
              </Field>
              <Field>
                <FieldLabel htmlFor="ret-activity">
                  Activity-log retention
                </FieldLabel>
                <NativeSelect id="ret-activity" defaultValue="forever">
                  <NativeSelectOption value="forever">
                    Forever (default)
                  </NativeSelectOption>
                  <NativeSelectOption value="365">1 year</NativeSelectOption>
                  <NativeSelectOption value="730">2 years</NativeSelectOption>
                </NativeSelect>
                <FieldDescription>
                  Separate from event retention. Entries are never edited, only
                  expired.
                </FieldDescription>
              </Field>
              <Field>
                <FieldLabel htmlFor="throttle">
                  Default alert throttle
                </FieldLabel>
                <NativeSelect id="throttle" defaultValue="15">
                  <NativeSelectOption value="5">
                    1 alert per 5 minutes
                  </NativeSelectOption>
                  <NativeSelectOption value="15">
                    1 alert per 15 minutes
                  </NativeSelectOption>
                  <NativeSelectOption value="60">
                    1 alert per hour
                  </NativeSelectOption>
                </NativeSelect>
              </Field>
            </FieldGroup>
          </CardContent>
          <Separator />
          <CardFooter className="justify-end gap-2">
            <Button variant="outline">Cancel</Button>
            <ReauthButton action="save organisation settings">
              Save changes
            </ReauthButton>
          </CardFooter>
        </Card>
      </div>
    </>
  )
}
