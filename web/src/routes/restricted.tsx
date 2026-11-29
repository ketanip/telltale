import * as React from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useNavigate } from "@tanstack/react-router"
import { CheckIcon, CircleAlertIcon, CopyIcon } from "lucide-react"
import { QRCodeSVG } from "qrcode.react"

import type { TotpSetupOutBody } from "@/api"
import {
  beginTotpSetupMutation,
  changePasswordMutation,
  confirmTotpSetupMutation,
  signOutMutation,
} from "@/api/@tanstack/react-query.gen"
import { AuthFrame } from "@/components/app/auth-frame"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Field,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  InputOTP,
  InputOTPGroup,
  InputOTPSlot,
} from "@/components/ui/input-otp"
import { toast } from "@/components/ui/toast"
import { problemMessage } from "@/lib/problem"

function useLeave() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  // Forget everything cached (the restriction changed what the person may do) and go on.
  return async () => {
    qc.clear()
    await navigate({ to: "/issues" })
  }
}

function useSignOutToSignIn() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const m = useMutation({
    ...signOutMutation(),
    onSuccess: async () => {
      qc.clear()
      await navigate({ to: "/sign-in" })
    },
  })
  return () => m.mutate({})
}

// Forced password change: whoami says restriction "password_change" (a first sign-in with a one-time
// password, or an admin reset).
export function ChangePasswordPage() {
  const leave = useLeave()
  const signOut = useSignOutToSignIn()
  const [current, setCurrent] = React.useState("")
  const [next, setNext] = React.useState("")
  const [again, setAgain] = React.useState("")
  const m = useMutation({
    ...changePasswordMutation(),
    meta: { silent: true },
    onSuccess: () => void leave(),
  })
  const mismatch = again !== "" && again !== next
  return (
    <AuthFrame>
      <Card>
        <form
          onSubmit={(e) => {
            e.preventDefault()
            m.mutate({
              body: { current_password: current, new_password: next },
            })
          }}
        >
          <CardHeader>
            <CardTitle>Choose a new password</CardTitle>
            <CardDescription>
              You&apos;re signed in with a one-time password. Choose a new one
              to continue.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              {m.error ? (
                <Alert variant="destructive">
                  <CircleAlertIcon />
                  <AlertTitle>Could not change the password</AlertTitle>
                  <AlertDescription>{problemMessage(m.error)}</AlertDescription>
                </Alert>
              ) : null}
              <Field>
                <FieldLabel htmlFor="cp-cur">
                  Current (one-time) password
                </FieldLabel>
                <Input
                  id="cp-cur"
                  type="password"
                  autoComplete="current-password"
                  autoFocus
                  value={current}
                  onChange={(e) => setCurrent(e.target.value)}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor="cp-new">New password</FieldLabel>
                <Input
                  id="cp-new"
                  type="password"
                  autoComplete="new-password"
                  value={next}
                  onChange={(e) => setNext(e.target.value)}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor="cp-conf">Repeat new password</FieldLabel>
                <Input
                  id="cp-conf"
                  type="password"
                  autoComplete="new-password"
                  aria-invalid={mismatch}
                  value={again}
                  onChange={(e) => setAgain(e.target.value)}
                />
                {mismatch ? (
                  <FieldDescription>
                    The passwords do not match.
                  </FieldDescription>
                ) : null}
              </Field>
            </FieldGroup>
          </CardContent>
          <CardFooter className="mt-4 flex-col items-stretch gap-2">
            <Button
              type="submit"
              disabled={!current || !next || next !== again || m.isPending}
            >
              Save and continue
            </Button>
            <Button type="button" variant="link" size="sm" onClick={signOut}>
              Sign out
            </Button>
          </CardFooter>
        </form>
      </Card>
    </AuthFrame>
  )
}

// Forced two-factor setup: whoami says restriction "2fa_setup". Steps: start, scan + confirm a code,
// then the recovery codes (shown once).
export function TwoFactorSetupPage() {
  const leave = useLeave()
  const signOut = useSignOutToSignIn()
  const [setup, setSetup] = React.useState<TotpSetupOutBody | null>(null)
  const [codes, setCodes] = React.useState<string[] | null>(null)
  const [code, setCode] = React.useState("")
  const [saved, setSaved] = React.useState(false)

  const begin = useMutation({
    ...beginTotpSetupMutation(),
    onSuccess: (d) => setSetup(d),
  })
  const confirm = useMutation({
    ...confirmTotpSetupMutation(),
    meta: { silent: true },
    onSuccess: (d) => setCodes(d.recovery_codes ?? []),
  })

  if (codes) {
    const text = codes.join("\n")
    return (
      <AuthFrame>
        <Card>
          <CardHeader>
            <CardTitle>Save your recovery codes</CardTitle>
            <CardDescription>
              Each code works once if you lose your authenticator. They are
              shown only now.
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <ul className="grid grid-cols-2 gap-1 border p-3 font-mono text-sm">
              {codes.map((c) => (
                <li key={c}>{c}</li>
              ))}
            </ul>
            <Button
              variant="outline"
              size="sm"
              onClick={() => {
                void navigator.clipboard?.writeText(text)
                toast.add({ type: "success", title: "Recovery codes copied" })
              }}
            >
              <CopyIcon /> Copy codes
            </Button>
            <Field orientation="horizontal">
              <Checkbox
                id="saved"
                checked={saved}
                onCheckedChange={(v) => setSaved(v === true)}
              />
              <FieldLabel htmlFor="saved">
                I stored these codes somewhere safe
              </FieldLabel>
            </Field>
          </CardContent>
          <CardFooter>
            <Button
              className="w-full"
              disabled={!saved}
              onClick={() => void leave()}
            >
              <CheckIcon /> Continue
            </Button>
          </CardFooter>
        </Card>
      </AuthFrame>
    )
  }

  return (
    <AuthFrame>
      <Card>
        <form
          onSubmit={(e) => {
            e.preventDefault()
            confirm.mutate({ body: { code } })
          }}
        >
          <CardHeader>
            <CardTitle>Set up two-factor authentication</CardTitle>
            <CardDescription>
              Your organisation requires a second factor. Use an authenticator
              app such as 1Password, Authy or Google Authenticator.
            </CardDescription>
          </CardHeader>
          <CardContent>
            {!setup ? (
              <Button
                type="button"
                onClick={() => begin.mutate({})}
                disabled={begin.isPending}
              >
                Start setup
              </Button>
            ) : (
              <FieldGroup>
                {confirm.error ? (
                  <Alert variant="destructive">
                    <CircleAlertIcon />
                    <AlertTitle>That code did not work</AlertTitle>
                    <AlertDescription>
                      {problemMessage(confirm.error)}
                    </AlertDescription>
                  </Alert>
                ) : null}
                <div className="flex justify-center border bg-white p-3">
                  <QRCodeSVG value={setup.otpauth_url} size={176} />
                </div>
                <Field>
                  <FieldLabel>Or enter this key by hand</FieldLabel>
                  <code className="border bg-muted px-2 py-1 font-mono text-xs break-all">
                    {setup.secret}
                  </code>
                </Field>
                <Field>
                  <FieldLabel>Code from the app</FieldLabel>
                  <InputOTP maxLength={6} value={code} onChange={setCode}>
                    <InputOTPGroup>
                      {[0, 1, 2, 3, 4, 5].map((i) => (
                        <InputOTPSlot key={i} index={i} className="size-10" />
                      ))}
                    </InputOTPGroup>
                  </InputOTP>
                </Field>
              </FieldGroup>
            )}
          </CardContent>
          <CardFooter className="mt-4 flex-col items-stretch gap-2">
            {setup ? (
              <Button
                type="submit"
                disabled={code.length < 6 || confirm.isPending}
              >
                Verify and turn on
              </Button>
            ) : null}
            <Button type="button" variant="link" size="sm" onClick={signOut}>
              Sign out
            </Button>
          </CardFooter>
        </form>
      </Card>
    </AuthFrame>
  )
}
