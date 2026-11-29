import * as React from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { DownloadIcon, ShieldCheckIcon } from "lucide-react"
import { QRCodeSVG } from "qrcode.react"

import type { TotpSetupOutBody } from "@/api"
import {
  beginTotpSetupMutation,
  changePasswordMutation,
  confirmTotpSetupMutation,
  countRecoveryCodesOptions,
  disableTotpMutation,
  getNotificationPreferencesOptions,
  listMySessionsOptions,
  regenerateRecoveryCodesMutation,
  revokeMySessionMutation,
  updateMyProfileMutation,
  updateNotificationPreferencesMutation,
} from "@/api/@tanstack/react-query.gen"
import {
  ago,
  Confirm,
  ListSkeleton,
  ok,
  Snippet,
  useRefresh,
  when,
} from "@/components/app/bits"
import { PageHeader } from "@/components/app/page-header"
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
  FieldTitle,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  InputOTP,
  InputOTPGroup,
  InputOTPSlot,
} from "@/components/ui/input-otp"
import { Switch } from "@/components/ui/switch"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { useWhoami } from "@/lib/auth"
import { problemMessage } from "@/lib/problem"

function ProfileCard() {
  const refresh = useRefresh()
  const user = useWhoami()?.user
  const [display, setDisplay] = React.useState(user?.display_name ?? "")
  const [email, setEmail] = React.useState(user?.email ?? "")
  const save = useMutation({
    ...updateMyProfileMutation(),
    onSuccess: () => {
      ok("Profile saved")
      refresh()
    },
  })
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle>Profile</CardTitle>
        <CardDescription>
          Your name and email (used for notifications).
        </CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="pf-name">Display name</FieldLabel>
            <Input
              id="pf-name"
              value={display}
              onChange={(e) => setDisplay(e.target.value)}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="pf-email">Email</FieldLabel>
            <Input
              id="pf-email"
              type="email"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
            />
          </Field>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          disabled={save.isPending}
          onClick={() =>
            save.mutate({
              body: { display_name: display, email: email || undefined },
            })
          }
        >
          Save profile
        </Button>
      </CardFooter>
    </Card>
  )
}

function PasswordCard() {
  const [cur, setCur] = React.useState("")
  const [next, setNext] = React.useState("")
  const [again, setAgain] = React.useState("")
  const m = useMutation({
    ...changePasswordMutation(),
    meta: { silent: true },
    onSuccess: () => {
      ok("Password changed", "Other sessions were signed out.")
      setCur("")
      setNext("")
      setAgain("")
    },
  })
  const mismatch = again !== "" && again !== next
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle>Change password</CardTitle>
        <CardDescription>
          You stay signed in on this device; other sessions are signed out.
        </CardDescription>
      </CardHeader>
      <form
        onSubmit={(e) => {
          e.preventDefault()
          m.mutate({ body: { current_password: cur, new_password: next } })
        }}
      >
        <CardContent>
          <FieldGroup>
            {m.error ? (
              <p className="text-sm text-destructive">
                {problemMessage(m.error)}
              </p>
            ) : null}
            <Field>
              <FieldLabel htmlFor="acc-cur">Current password</FieldLabel>
              <Input
                id="acc-cur"
                type="password"
                autoComplete="current-password"
                value={cur}
                onChange={(e) => setCur(e.target.value)}
              />
            </Field>
            <div className="grid grid-cols-2 gap-3">
              <Field>
                <FieldLabel htmlFor="acc-new">New password</FieldLabel>
                <Input
                  id="acc-new"
                  type="password"
                  autoComplete="new-password"
                  value={next}
                  onChange={(e) => setNext(e.target.value)}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor="acc-rep">Repeat new password</FieldLabel>
                <Input
                  id="acc-rep"
                  type="password"
                  autoComplete="new-password"
                  aria-invalid={mismatch}
                  value={again}
                  onChange={(e) => setAgain(e.target.value)}
                />
                {mismatch ? (
                  <FieldDescription>Passwords do not match.</FieldDescription>
                ) : null}
              </Field>
            </div>
          </FieldGroup>
        </CardContent>
        <CardFooter className="mt-4 justify-end">
          <Button
            type="submit"
            disabled={!cur || !next || mismatch || m.isPending}
          >
            Change password
          </Button>
        </CardFooter>
      </form>
    </Card>
  )
}

function Codes({
  codes,
  onClose,
  title,
}: {
  codes: string[]
  onClose: () => void
  title: string
}) {
  const text = codes.join("\n")
  const download = () => {
    const url = URL.createObjectURL(new Blob([text], { type: "text/plain" }))
    const a = document.createElement("a")
    a.href = url
    a.download = "recovery-codes.txt"
    a.click()
    URL.revokeObjectURL(url)
  }
  return (
    <div className="grid gap-3">
      <p className="text-sm">{title}</p>
      <Snippet title="Recovery codes" value={text} />
      <div className="flex justify-between">
        <Button variant="outline" size="sm" onClick={download}>
          <DownloadIcon /> Download
        </Button>
        <Button onClick={onClose}>I saved them</Button>
      </div>
    </div>
  )
}

function SetupDialog({ onClose }: { onClose: () => void }) {
  const refresh = useRefresh()
  const [setup, setSetup] = React.useState<TotpSetupOutBody | null>(null)
  const [code, setCode] = React.useState("")
  const [codes, setCodes] = React.useState<string[] | null>(null)
  const begin = useMutation({
    ...beginTotpSetupMutation(),
    onSuccess: setSetup,
  })
  const confirm = useMutation({
    ...confirmTotpSetupMutation(),
    meta: { silent: true },
    onSuccess: (d) => {
      setCodes(d.recovery_codes ?? [])
      refresh()
    },
  })
  React.useEffect(() => {
    begin.mutate({})
    // Start once when the dialog opens.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  return (
    <Dialog open onOpenChange={(o) => !o && !codes && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Set up two-factor authentication</DialogTitle>
          <DialogDescription>
            Use an authenticator app such as 1Password, Authy or Google
            Authenticator.
          </DialogDescription>
        </DialogHeader>
        {codes ? (
          <Codes
            codes={codes}
            onClose={onClose}
            title="Save these recovery codes somewhere safe. Each works once if you lose your phone. They are shown only now."
          />
        ) : setup ? (
          <>
            <div className="flex items-start gap-4">
              <div className="border bg-white p-2">
                <QRCodeSVG value={setup.otpauth_url} size={150} />
              </div>
              <div className="grid min-w-0 flex-1 gap-1 text-xs text-muted-foreground">
                <span>Can&apos;t scan? Enter this key by hand:</span>
                <code className="border bg-muted px-2 py-1 font-mono break-all">
                  {setup.secret}
                </code>
              </div>
            </div>
            <Field>
              <FieldLabel>Code from the app</FieldLabel>
              <InputOTP maxLength={6} value={code} onChange={setCode}>
                <InputOTPGroup>
                  {[0, 1, 2, 3, 4, 5].map((i) => (
                    <InputOTPSlot key={i} index={i} className="size-10" />
                  ))}
                </InputOTPGroup>
              </InputOTP>
              {confirm.error ? (
                <FieldDescription className="text-destructive">
                  {problemMessage(confirm.error)}
                </FieldDescription>
              ) : null}
            </Field>
            <DialogFooter>
              <Button variant="outline" onClick={onClose}>
                Cancel
              </Button>
              <Button
                disabled={code.length < 6 || confirm.isPending}
                onClick={() => confirm.mutate({ body: { code } })}
              >
                Verify and turn on
              </Button>
            </DialogFooter>
          </>
        ) : (
          <ListSkeleton rows={2} />
        )}
      </DialogContent>
    </Dialog>
  )
}

function TwoFactorCard() {
  const refresh = useRefresh()
  const user = useWhoami()?.user
  const on = user?.totp_enabled ?? false
  const [setup, setSetup] = React.useState(false)
  const [off, setOff] = React.useState(false)
  const [regen, setRegen] = React.useState(false)
  const [fresh, setFresh] = React.useState<string[] | null>(null)
  const left = useQuery({
    ...countRecoveryCodesOptions(),
    enabled: on,
    meta: { silent: true },
  })
  const disable = useMutation({
    ...disableTotpMutation(),
    onSuccess: () => {
      ok("Two-factor authentication turned off")
      refresh()
    },
  })
  const regenerate = useMutation({
    ...regenerateRecoveryCodesMutation(),
    onSuccess: (d) => {
      setFresh(d.recovery_codes ?? [])
      refresh()
    },
  })
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          Two-factor authentication
          {on ? <Badge>on</Badge> : <Badge variant="outline">off</Badge>}
        </CardTitle>
        <CardDescription>
          {on
            ? `You are asked for a code at every sign-in.${left.data ? ` ${left.data.remaining} recovery codes left.` : ""}`
            : "Add a second step at sign-in with an authenticator app."}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-wrap items-center gap-2">
        {on ? (
          <>
            <Button variant="outline" size="sm" onClick={() => setRegen(true)}>
              Regenerate recovery codes
            </Button>
            <Button
              variant="destructive"
              size="sm"
              onClick={() => setOff(true)}
            >
              Turn off
            </Button>
          </>
        ) : (
          <Button size="sm" onClick={() => setSetup(true)}>
            <ShieldCheckIcon /> Set up
          </Button>
        )}
      </CardContent>
      {setup ? <SetupDialog onClose={() => setSetup(false)} /> : null}
      <Confirm
        open={off}
        onOpenChange={setOff}
        destructive
        title="Turn off two-factor authentication?"
        description="Your account will only need a password. This needs re-authentication."
        confirmLabel="Turn off"
        onConfirm={() => disable.mutate({})}
      />
      <Confirm
        open={regen}
        onOpenChange={setRegen}
        title="Regenerate recovery codes?"
        description="The old codes stop working."
        confirmLabel="Regenerate"
        onConfirm={() => regenerate.mutate({})}
      />
      <Dialog open={fresh !== null} onOpenChange={(o) => !o && setFresh(null)}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>New recovery codes</DialogTitle>
          </DialogHeader>
          {fresh ? (
            <Codes
              codes={fresh}
              onClose={() => setFresh(null)}
              title="The old codes no longer work. These are shown only now."
            />
          ) : null}
        </DialogContent>
      </Dialog>
    </Card>
  )
}

function SessionsCard() {
  const refresh = useRefresh()
  const q = useQuery(listMySessionsOptions())
  const revoke = useMutation({
    ...revokeMySessionMutation(),
    onSuccess: () => {
      ok("Session signed out")
      refresh()
    },
  })
  const rows = q.data?.sessions ?? []
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle>My sessions</CardTitle>
        <CardDescription>
          Where you are signed in. Sign out any you do not recognise.
        </CardDescription>
      </CardHeader>
      <CardContent>
        {q.isLoading ? (
          <ListSkeleton rows={2} />
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Device</TableHead>
                <TableHead>Last active</TableHead>
                <TableHead>Expires</TableHead>
                <TableHead />
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((s) => (
                <TableRow key={s.id}>
                  <TableCell className="max-w-64 whitespace-normal">
                    <div className="truncate text-sm">
                      {s.user_agent || "Unknown device"}
                    </div>
                    <div className="text-xs text-muted-foreground">{s.ip}</div>
                  </TableCell>
                  <TableCell className="text-xs text-muted-foreground">
                    {ago(s.last_seen_at)}
                  </TableCell>
                  <TableCell className="text-xs text-muted-foreground">
                    {when(s.expires_at)}
                  </TableCell>
                  <TableCell className="text-right">
                    {s.current ? (
                      <Badge variant="secondary">this device</Badge>
                    ) : (
                      <Button
                        variant="ghost"
                        size="xs"
                        disabled={revoke.isPending}
                        onClick={() =>
                          revoke.mutate({ path: { session_id: s.id } })
                        }
                      >
                        Sign out
                      </Button>
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </CardContent>
    </Card>
  )
}

function PrefsCard() {
  const refresh = useRefresh()
  const q = useQuery(getNotificationPreferencesOptions())
  const save = useMutation({
    ...updateNotificationPreferencesMutation(),
    onSuccess: refresh,
  })
  const prefs = [
    {
      key: "email_alerts" as const,
      title: "Alert emails",
      text: "Email me when an alert rule notifies me (assigned, watching or owner).",
    },
    {
      key: "weekly_digest" as const,
      title: "Weekly digest",
      text: "Monday morning summary of new and resolved issues.",
    },
  ]
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle>Notifications for me</CardTitle>
        <CardDescription>
          Personal email preferences. Team channels are set under Notification
          channels.
        </CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          {prefs.map((p) => (
            <Field key={p.key} orientation="horizontal">
              <FieldContent>
                <FieldTitle>{p.title}</FieldTitle>
                <FieldDescription>{p.text}</FieldDescription>
              </FieldContent>
              <Switch
                aria-label={p.title}
                checked={q.data?.[p.key] ?? false}
                disabled={!q.data || save.isPending}
                onCheckedChange={(v) => save.mutate({ body: { [p.key]: v } })}
              />
            </Field>
          ))}
        </FieldGroup>
      </CardContent>
    </Card>
  )
}

export function AccountPage() {
  const user = useWhoami()?.user
  return (
    <>
      <PageHeader
        title="My account"
        description={
          user
            ? `${user.display_name || user.username} · ${user.username} · ${user.role}`
            : ""
        }
      />
      <div className="grid max-w-3xl gap-4">
        <ProfileCard key={user?.id} />
        <PasswordCard />
        <TwoFactorCard />
        <SessionsCard />
        <PrefsCard />
      </div>
    </>
  )
}
