import * as React from "react"
import { useMutation } from "@tanstack/react-query"
import { ShieldCheckIcon } from "lucide-react"

import { reauthenticateMutation } from "@/api/@tanstack/react-query.gen"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  InputOTP,
  InputOTPGroup,
  InputOTPSlot,
} from "@/components/ui/input-otp"
import { problemMessage } from "@/lib/problem"
import { reauthPending, resolveReauth, subscribeReauth } from "@/lib/reauth"

// The "sudo" dialog (D-auth): shown when a sensitive action answers 403 reauth_required. Confirming
// repeats the original request; cancelling lets it fail.
export function ReauthHost() {
  const open = React.useSyncExternalStore(subscribeReauth, reauthPending)
  const [password, setPassword] = React.useState("")
  const [code, setCode] = React.useState("")
  const m = useMutation({
    ...reauthenticateMutation(),
    meta: { silent: true },
    onSuccess: () => {
      setPassword("")
      setCode("")
      resolveReauth(true)
    },
  })

  const cancel = () => {
    m.reset()
    setPassword("")
    setCode("")
    resolveReauth(false)
  }

  return (
    <Dialog open={open} onOpenChange={(o) => !o && cancel()}>
      <DialogContent className="sm:max-w-sm">
        <form
          className="flex flex-col gap-4"
          onSubmit={(e) => {
            e.preventDefault()
            m.mutate({ body: { password, code: code || undefined } })
          }}
        >
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <ShieldCheckIcon className="size-4" /> Confirm it&apos;s you
            </DialogTitle>
            <DialogDescription>
              This action needs your password again. If two-factor is on, add a
              code from your authenticator app. You stay confirmed for 10
              minutes.
            </DialogDescription>
          </DialogHeader>
          <FieldGroup>
            {m.error ? (
              <Alert variant="destructive">
                <AlertDescription>{problemMessage(m.error)}</AlertDescription>
              </Alert>
            ) : null}
            <Field>
              <FieldLabel htmlFor="reauth-pw">Password</FieldLabel>
              <Input
                id="reauth-pw"
                type="password"
                autoComplete="current-password"
                autoFocus
                value={password}
                onChange={(e) => setPassword(e.target.value)}
              />
            </Field>
            <Field>
              <FieldLabel>Authenticator code (if two-factor is on)</FieldLabel>
              <InputOTP maxLength={6} value={code} onChange={setCode}>
                <InputOTPGroup>
                  {[0, 1, 2, 3, 4, 5].map((i) => (
                    <InputOTPSlot key={i} index={i} />
                  ))}
                </InputOTPGroup>
              </InputOTP>
            </Field>
          </FieldGroup>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={cancel}>
              Cancel
            </Button>
            <Button type="submit" disabled={!password || m.isPending}>
              Confirm
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
