import * as React from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useNavigate } from "@tanstack/react-router"
import { CircleAlertIcon } from "lucide-react"

import type { SignInResult } from "@/api"
import {
  completeSignInMutation,
  signInMutation,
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
import { useBranding } from "@/lib/branding"
import { asProblem, problemMessage } from "@/lib/problem"

// Where to go after signing in: the path the person was sent away from, only if it stays in the app.
function safeRedirect(r?: string) {
  return r && r.startsWith("/") && !r.startsWith("//") ? r : "/issues"
}

export function SignInPage({ redirect }: { redirect?: string }) {
  const b = useBranding()
  const qc = useQueryClient()
  const navigate = useNavigate()
  const [username, setUsername] = React.useState("")
  const [password, setPassword] = React.useState("")
  const [challenge, setChallenge] = React.useState<string | null>(null)
  const [code, setCode] = React.useState("")
  const [recovery, setRecovery] = React.useState(false)

  const done = async () => {
    qc.clear()
    await navigate({ to: safeRedirect(redirect) })
  }

  const signIn = useMutation({
    ...signInMutation(),
    meta: { silent: true },
    onSuccess: (data) => {
      const r = data as SignInResult
      if (r.status === "two_factor_required" && r.challenge) {
        setChallenge(r.challenge)
      } else {
        void done()
      }
    },
  })
  const complete = useMutation({
    ...completeSignInMutation(),
    meta: { silent: true },
    onSuccess: () => void done(),
  })

  const error = signIn.error ?? complete.error
  const problem = asProblem(error)

  if (challenge) {
    return (
      <AuthFrame>
        <Card>
          <form
            onSubmit={(e) => {
              e.preventDefault()
              complete.mutate({ body: { challenge, code } })
            }}
          >
            <CardHeader>
              <CardTitle>Two-factor authentication</CardTitle>
              <CardDescription>
                {recovery
                  ? "Enter one of your recovery codes. Each works once."
                  : "Enter the 6-digit code from your authenticator app."}
              </CardDescription>
            </CardHeader>
            <CardContent>
              <FieldGroup>
                {error ? (
                  <Alert variant="destructive">
                    <CircleAlertIcon />
                    <AlertTitle>
                      {problem?.title ?? "Sign-in failed"}
                    </AlertTitle>
                    <AlertDescription>{problemMessage(error)}</AlertDescription>
                  </Alert>
                ) : null}
                {recovery ? (
                  <Field>
                    <FieldLabel htmlFor="rc">Recovery code</FieldLabel>
                    <Input
                      id="rc"
                      autoFocus
                      autoComplete="one-time-code"
                      placeholder="xxxx-xxxx-xxxx"
                      value={code}
                      onChange={(e) => setCode(e.target.value.trim())}
                    />
                  </Field>
                ) : (
                  <Field>
                    <FieldLabel>Code</FieldLabel>
                    <InputOTP
                      maxLength={6}
                      value={code}
                      autoFocus
                      onChange={setCode}
                    >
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
            <CardFooter className="mt-4 flex-col items-stretch gap-2">
              <Button type="submit" disabled={!code || complete.isPending}>
                Verify
              </Button>
              <Button
                type="button"
                variant="link"
                size="sm"
                onClick={() => {
                  setRecovery((r) => !r)
                  setCode("")
                  complete.reset()
                }}
              >
                {recovery
                  ? "Use the authenticator app instead"
                  : "Use a recovery code instead"}
              </Button>
            </CardFooter>
          </form>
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
            signIn.mutate({ body: { username, password } })
          }}
        >
          <CardHeader>
            <CardTitle>Sign in</CardTitle>
            {b.sign_in_text ? (
              <CardDescription>{b.sign_in_text}</CardDescription>
            ) : null}
          </CardHeader>
          <CardContent>
            <FieldGroup>
              {error ? (
                <Alert variant="destructive">
                  <CircleAlertIcon />
                  <AlertTitle>{problem?.title ?? "Sign-in failed"}</AlertTitle>
                  <AlertDescription>{problemMessage(error)}</AlertDescription>
                </Alert>
              ) : null}
              <Field>
                <FieldLabel htmlFor="si-user">Username</FieldLabel>
                <Input
                  id="si-user"
                  autoComplete="username"
                  autoFocus
                  value={username}
                  onChange={(e) => setUsername(e.target.value)}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor="si-pw">Password</FieldLabel>
                <Input
                  id="si-pw"
                  type="password"
                  autoComplete="current-password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                />
              </Field>
            </FieldGroup>
          </CardContent>
          <CardFooter className="mt-4 flex-col items-stretch gap-2">
            <Button
              type="submit"
              disabled={!username || !password || signIn.isPending}
            >
              Sign in
            </Button>
            <p className="text-center text-xs text-muted-foreground">
              Forgot your password? Ask an admin to reset it.
            </p>
          </CardFooter>
        </form>
      </Card>
    </AuthFrame>
  )
}
