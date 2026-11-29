import * as React from "react"
import { ShieldCheckIcon } from "lucide-react"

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
import {
  InputOTP,
  InputOTPGroup,
  InputOTPSlot,
} from "@/components/ui/input-otp"
import { Input } from "@/components/ui/input"

// "Sudo" dialog: sensitive actions ask for the password and a TOTP code again.
export function ReauthDialog({
  open,
  onOpenChange,
  action,
  onConfirm,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  action: string
  onConfirm?: () => void
}) {
  const [code, setCode] = React.useState("")
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-sm">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <ShieldCheckIcon className="size-4" /> Confirm it&apos;s you
          </DialogTitle>
          <DialogDescription>
            To {action}, enter your password and a code from your authenticator
            app. You stay confirmed for 5 minutes.
          </DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="reauth-pw">Password</FieldLabel>
            <Input
              id="reauth-pw"
              type="password"
              defaultValue="correct-horse-battery"
            />
          </Field>
          <Field>
            <FieldLabel>Authenticator code</FieldLabel>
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
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            Cancel
          </Button>
          <Button
            onClick={() => {
              onOpenChange(false)
              onConfirm?.()
            }}
          >
            Confirm
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// A button that asks for re-authentication before doing anything.
export function ReauthButton({
  action,
  children,
  onConfirm,
  ...props
}: Omit<React.ComponentProps<typeof Button>, "onClick"> & {
  action: string
  onConfirm?: () => void
}) {
  const [open, setOpen] = React.useState(false)
  return (
    <>
      <Button {...props} onClick={() => setOpen(true)}>
        {children}
      </Button>
      <ReauthDialog
        open={open}
        onOpenChange={setOpen}
        action={action}
        onConfirm={onConfirm}
      />
    </>
  )
}
