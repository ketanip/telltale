import * as React from "react"
import {
  ActivityIcon,
  CircleAlertIcon,
  LockIcon,
  ShieldCheckIcon,
} from "lucide-react"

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
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { go } from "../Shell"

export const branding = {
  name: "Telltale",
  org: "Example Org",
  signInText: "Internal use only — activity is logged.",
}

function AuthFrame({
  children,
  footer,
}: {
  children: React.ReactNode
  footer?: React.ReactNode
}) {
  return (
    <div className="flex min-h-svh flex-col items-center justify-center gap-6 bg-muted/40 p-6">
      <div className="flex items-center gap-2">
        <div className="flex size-9 items-center justify-center bg-primary text-primary-foreground">
          <ActivityIcon className="size-5" />
        </div>
        <div className="leading-tight">
          <div className="text-lg font-semibold">{branding.name}</div>
          <div className="text-xs text-muted-foreground">{branding.org}</div>
        </div>
      </div>
      <div className="w-full max-w-sm">{children}</div>
      {footer}
    </div>
  )
}

type SignInState = "normal" | "wrong" | "locked" | "first"

const stateLabels: [SignInState, string][] = [
  ["normal", "normal"],
  ["wrong", "wrong password"],
  ["locked", "locked out"],
  ["first", "first sign-in"],
]

export function SignInScreen() {
  const [state, setState] = React.useState<SignInState>("normal")
  const locked = state === "locked"
  return (
    <AuthFrame
      footer={
        <div className="flex items-center gap-2 text-xs text-muted-foreground">
          <span>mockup state</span>
          <ToggleGroup
            variant="outline"
            size="sm"
            value={[state]}
            onValueChange={(v) => {
              if (v.length) setState(String(v[v.length - 1]) as SignInState)
            }}
          >
            {stateLabels.map(([v, l]) => (
              <ToggleGroupItem key={v} value={v}>
                {l}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        </div>
      }
    >
      <Card>
        <CardHeader>
          <CardTitle>Sign in</CardTitle>
          <CardDescription>{branding.signInText}</CardDescription>
        </CardHeader>
        <CardContent>
          <FieldGroup>
            {state === "wrong" ? (
              <Alert variant="destructive">
                <CircleAlertIcon />
                <AlertTitle>Wrong username or password</AlertTitle>
                <AlertDescription>
                  3 attempts left before this account is locked for 15 minutes.
                </AlertDescription>
              </Alert>
            ) : null}
            {locked ? (
              <Alert variant="destructive">
                <LockIcon />
                <AlertTitle>Too many attempts</AlertTitle>
                <AlertDescription>
                  This account is locked. Try again in 14 min, or ask an admin
                  to unlock it.
                </AlertDescription>
              </Alert>
            ) : null}
            {state === "first" ? (
              <Alert>
                <ShieldCheckIcon />
                <AlertTitle>First time here?</AlertTitle>
                <AlertDescription>
                  Use the username and one-time password your admin gave you.
                  You will choose a new password next.
                </AlertDescription>
              </Alert>
            ) : null}
            <Field>
              <FieldLabel htmlFor="si-user">Username</FieldLabel>
              <Input
                id="si-user"
                autoComplete="username"
                defaultValue={state === "first" ? "sam.park" : "alex.kim"}
                disabled={locked}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="si-pw">
                {state === "first" ? "One-time password" : "Password"}
              </FieldLabel>
              <Input
                id="si-pw"
                type="password"
                defaultValue="hunter2hunter2"
                aria-invalid={state === "wrong"}
                disabled={locked}
              />
            </Field>
          </FieldGroup>
        </CardContent>
        <CardFooter className="flex-col items-stretch gap-2">
          <Button
            disabled={locked}
            onClick={() =>
              go(state === "first" ? "/change-password" : "/signin/2fa")
            }
          >
            Sign in
          </Button>
          <p className="text-center text-xs text-muted-foreground">
            Forgot your password? Ask an admin to reset it.
          </p>
        </CardFooter>
      </Card>
    </AuthFrame>
  )
}

export function TwoFactorScreen() {
  const [code, setCode] = React.useState("")
  const [recovery, setRecovery] = React.useState(false)
  return (
    <AuthFrame>
      <Card>
        <CardHeader>
          <CardTitle>Two-factor authentication</CardTitle>
          <CardDescription>
            {recovery
              ? "Enter one of your 10 recovery codes. Each works once."
              : "Enter the 6-digit code from your authenticator app."}
          </CardDescription>
        </CardHeader>
        <CardContent>
          <FieldGroup>
            {recovery ? (
              <Field>
                <FieldLabel htmlFor="rc">Recovery code</FieldLabel>
                <Input id="rc" placeholder="xxxx-xxxx-xxxx" />
              </Field>
            ) : (
              <Field>
                <FieldLabel>Code</FieldLabel>
                <InputOTP maxLength={6} value={code} onChange={setCode}>
                  <InputOTPGroup>
                    {[0, 1, 2, 3, 4, 5].map((i) => (
                      <InputOTPSlot key={i} index={i} className="size-10" />
                    ))}
                  </InputOTPGroup>
                </InputOTP>
                <FieldDescription>
                  Codes change every 30 seconds.
                </FieldDescription>
              </Field>
            )}
          </FieldGroup>
        </CardContent>
        <CardFooter className="flex-col items-stretch gap-2">
          <Button onClick={() => go("/issues")}>Verify</Button>
          <Button
            variant="link"
            size="sm"
            onClick={() => setRecovery((r) => !r)}
          >
            {recovery
              ? "Use the authenticator app instead"
              : "Use a recovery code instead"}
          </Button>
        </CardFooter>
      </Card>
    </AuthFrame>
  )
}

export function ChangePasswordScreen() {
  const hints = ["At least 12 characters (set by compliance mode: hipaa)"]
  return (
    <AuthFrame>
      <Card>
        <CardHeader>
          <CardTitle>Choose a new password</CardTitle>
          <CardDescription>
            You&apos;re signed in with a one-time password. Choose a new one.
          </CardDescription>
        </CardHeader>
        <CardContent>
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="cp-new">New password</FieldLabel>
              <Input
                id="cp-new"
                type="password"
                defaultValue="tangerine-orbit-47"
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="cp-conf">Repeat new password</FieldLabel>
              <Input
                id="cp-conf"
                type="password"
                defaultValue="tangerine-orbit-47"
              />
            </Field>
            <ul className="grid gap-1 text-xs text-muted-foreground">
              {hints.map((h) => (
                <li key={h}>✓ {h}</li>
              ))}
            </ul>
          </FieldGroup>
        </CardContent>
        <CardFooter>
          <Button className="w-full" onClick={() => go("/issues")}>
            Save and continue
          </Button>
        </CardFooter>
      </Card>
    </AuthFrame>
  )
}
