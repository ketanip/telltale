import * as React from "react"
import { DownloadIcon, ShieldCheckIcon } from "lucide-react"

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
  CodeBlock,
  CodeBlockActions,
  CodeBlockContent,
  CodeBlockCopyButton,
  CodeBlockHeader,
  CodeBlockTitle,
} from "@/components/ui/code-block"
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
import { Progress } from "@/components/ui/progress"
import { Switch } from "@/components/ui/switch"
import { PageHeader } from "../bits"
import { ReauthButton } from "../Reauth"

const secret =
  "otpauth://totp/Telltale:alex.kim?secret=JBSWY3DPEHPK3PXP&issuer=Telltale"
const recoveryCodes = [
  "k3m9-x7qa-p2wd",
  "h8vt-n4ze-r6yc",
  "b5ju-f1ls-g9ox",
  "q2dn-m8ka-t3ve",
  "w7ph-c4zi-y1ub",
  "e6gr-s9ja-l5nm",
  "z3xo-d8fv-u2tq",
  "a1ky-h7pw-n6cb",
  "j4ie-r2mz-o9ls",
  "v5tc-g3xq-f8da",
].join("\n")

function FakeQr() {
  // Placeholder only: a bordered square with a deterministic pattern.
  const cells = Array.from({ length: 21 * 21 }, (_, i) => {
    const x = i % 21
    const y = Math.floor(i / 21)
    const finder = (x < 7 && y < 7) || (x > 13 && y < 7) || (x < 7 && y > 13)
    return finder
      ? x % 6 === 0 ||
          y % 6 === 0 ||
          (x % 6 > 1 && x % 6 < 5 && y % 6 > 1 && y % 6 < 5) ||
          (x > 13 && (x - 14) % 6 === 0)
      : (x * 7 + y * 13 + x * y) % 3 === 0
  })
  return (
    <div className="grid size-40 shrink-0 grid-cols-[repeat(21,1fr)] border-2 bg-white p-2">
      {cells.map((on, i) => (
        <div key={i} className={on ? "bg-black" : "bg-white"} />
      ))}
    </div>
  )
}

function SetupDialog({
  open,
  onOpenChange,
  onDone,
}: {
  open: boolean
  onOpenChange: (o: boolean) => void
  onDone: () => void
}) {
  const [step, setStep] = React.useState(1)
  const [code, setCode] = React.useState("")
  return (
    <Dialog
      open={open}
      onOpenChange={(o) => {
        if (o) {
          setStep(1)
          setCode("")
        }
        onOpenChange(o)
      }}
    >
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Set up two-factor authentication</DialogTitle>
          <DialogDescription>Step {step} of 3</DialogDescription>
        </DialogHeader>
        <Progress value={(step / 3) * 100} />
        {step === 1 ? (
          <div className="grid gap-3">
            <p className="text-sm">
              Scan this QR code with an authenticator app (1Password, Authy,
              Google Authenticator).
            </p>
            <div className="flex items-start gap-4">
              <FakeQr />
              <div className="grid min-w-0 flex-1 gap-1 text-xs text-muted-foreground">
                <span>Can&apos;t scan? Enter this key by hand:</span>
                <CodeBlock size="sm">
                  <CodeBlockHeader>
                    <CodeBlockTitle>otpauth secret</CodeBlockTitle>
                    <CodeBlockActions>
                      <CodeBlockCopyButton value={secret} />
                    </CodeBlockActions>
                  </CodeBlockHeader>
                  <CodeBlockContent className="break-all whitespace-pre-wrap">
                    {secret}
                  </CodeBlockContent>
                </CodeBlock>
              </div>
            </div>
          </div>
        ) : null}
        {step === 2 ? (
          <div className="grid gap-3">
            <p className="text-sm">
              Enter the 6-digit code your app shows now, to prove it works.
            </p>
            <InputOTP maxLength={6} value={code} onChange={setCode}>
              <InputOTPGroup>
                {[0, 1, 2, 3, 4, 5].map((i) => (
                  <InputOTPSlot key={i} index={i} className="size-10" />
                ))}
              </InputOTPGroup>
            </InputOTP>
          </div>
        ) : null}
        {step === 3 ? (
          <div className="grid gap-3">
            <p className="text-sm">
              Save these 10 recovery codes somewhere safe. Each works once if
              you lose your phone. They are shown only now.
            </p>
            <CodeBlock size="sm">
              <CodeBlockHeader>
                <CodeBlockTitle>Recovery codes</CodeBlockTitle>
                <CodeBlockActions>
                  <Button variant="ghost" size="xs">
                    <DownloadIcon /> Download
                  </Button>
                  <CodeBlockCopyButton value={recoveryCodes} />
                </CodeBlockActions>
              </CodeBlockHeader>
              <CodeBlockContent>{recoveryCodes}</CodeBlockContent>
            </CodeBlock>
          </div>
        ) : null}
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            Cancel
          </Button>
          {step < 3 ? (
            <Button onClick={() => setStep(step + 1)}>
              {step === 1 ? "Next" : "Verify"}
            </Button>
          ) : (
            <Button
              onClick={() => {
                onOpenChange(false)
                onDone()
              }}
            >
              I saved them
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

const prefs = [
  {
    id: "n-assigned",
    title: "Issues assigned to me",
    text: "Email me when an issue is assigned to me.",
    on: true,
  },
  {
    id: "n-regress",
    title: "Regressions in my projects",
    text: "A resolved issue came back.",
    on: true,
  },
  {
    id: "n-agent",
    title: "Agent proposals waiting for approval",
    text: "An agent asked to resolve or ignore something.",
    on: true,
  },
  {
    id: "n-digest",
    title: "Weekly digest",
    text: "Monday morning summary of new and resolved issues.",
    on: false,
  },
]

export function AccountScreen() {
  const [tfa, setTfa] = React.useState(false)
  const [setup, setSetup] = React.useState(false)
  return (
    <>
      <PageHeader
        title="My account"
        description="Alex Kim · alex.kim · admin"
      />
      <div className="grid max-w-3xl gap-4">
        <Card size="sm">
          <CardHeader>
            <CardTitle>Change password</CardTitle>
            <CardDescription>
              At least 12 characters (hipaa mode). You stay signed in on this
              device; other sessions are signed out.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              <Field>
                <FieldLabel htmlFor="acc-cur">Current password</FieldLabel>
                <Input
                  id="acc-cur"
                  type="password"
                  defaultValue="xxxxxxxxxxxx"
                />
              </Field>
              <div className="grid grid-cols-2 gap-3">
                <Field>
                  <FieldLabel htmlFor="acc-new">New password</FieldLabel>
                  <Input id="acc-new" type="password" />
                </Field>
                <Field>
                  <FieldLabel htmlFor="acc-rep">Repeat new password</FieldLabel>
                  <Input id="acc-rep" type="password" />
                </Field>
              </div>
            </FieldGroup>
          </CardContent>
          <CardFooter className="justify-end">
            <Button>Change password</Button>
          </CardFooter>
        </Card>

        <Card size="sm">
          <CardHeader>
            <CardTitle className="flex items-center gap-2">
              Two-factor authentication
              {tfa ? <Badge>on</Badge> : <Badge variant="outline">off</Badge>}
            </CardTitle>
            <CardDescription>
              {tfa
                ? "On since 29 Nov. You are asked for a code at every sign-in."
                : "Add a second step at sign-in with an authenticator app. Required for everyone in hipaa mode."}
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-wrap items-center gap-2">
            {tfa ? (
              <>
                <ReauthButton
                  variant="outline"
                  size="sm"
                  action="regenerate your recovery codes"
                >
                  Regenerate recovery codes
                </ReauthButton>
                <ReauthButton
                  variant="destructive"
                  size="sm"
                  action="turn off two-factor authentication"
                  onConfirm={() => setTfa(false)}
                >
                  Turn off
                </ReauthButton>
              </>
            ) : (
              <Button size="sm" onClick={() => setSetup(true)}>
                <ShieldCheckIcon /> Set up
              </Button>
            )}
          </CardContent>
        </Card>
        {setup ? (
          <SetupDialog
            open
            onOpenChange={setSetup}
            onDone={() => setTfa(true)}
          />
        ) : null}

        <Card size="sm">
          <CardHeader>
            <CardTitle>Notifications for me</CardTitle>
            <CardDescription>
              Personal email preferences. Team channels are set under
              Notification channels.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              {prefs.map((p) => (
                <Field key={p.id} orientation="horizontal">
                  <FieldContent>
                    <FieldTitle>{p.title}</FieldTitle>
                    <FieldDescription>{p.text}</FieldDescription>
                  </FieldContent>
                  <Switch id={p.id} defaultChecked={p.on} />
                </Field>
              ))}
            </FieldGroup>
          </CardContent>
        </Card>
      </div>
    </>
  )
}
