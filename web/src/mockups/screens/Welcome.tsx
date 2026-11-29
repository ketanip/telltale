import * as React from "react"
import { ActivityIcon, CheckIcon } from "lucide-react"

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
import { Separator } from "@/components/ui/separator"

const steps = [
  "Create admin",
  "Organisation",
  "First project",
  "Copy DSN",
  "Send test error",
  "Done",
]
const active = 3

const dsn = "https://7c1f0a52d9e34b2e@telltale.example.com/1"
const snippet = `import * as Sentry from "@sentry/react"

Sentry.init({
  dsn: "${dsn}",
  release: "web-shop@2.14.0",
})`

export function WelcomeScreen() {
  return (
    <div className="mx-auto flex w-full max-w-3xl flex-col gap-6 py-6">
      <div className="flex items-center gap-2">
        <div className="flex size-8 items-center justify-center bg-primary text-primary-foreground">
          <ActivityIcon className="size-4" />
        </div>
        <div>
          <h1 className="text-lg font-semibold">Welcome to Telltale</h1>
          <p className="text-sm text-muted-foreground">
            Six steps from a fresh install to your first error.
          </p>
        </div>
      </div>

      <div className="flex items-center gap-2">
        {steps.map((s, i) => (
          <React.Fragment key={s}>
            <Badge
              variant={
                i === active ? "default" : i < active ? "secondary" : "outline"
              }
              className="h-6 gap-1.5 px-2"
            >
              {i < active ? <CheckIcon /> : <span>{i + 1}</span>}
              {s}
            </Badge>
            {i < steps.length - 1 ? (
              <Separator className="min-w-3 flex-1 data-horizontal:w-auto" />
            ) : null}
          </React.Fragment>
        ))}
      </div>

      <Card>
        <CardHeader>
          <CardTitle>4. Copy your DSN and SDK snippet</CardTitle>
          <CardDescription>
            Apps keep their Sentry® SDK. Only the DSN changes. The host comes
            from <Badge variant="outline">telltale.yml</Badge>.
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          <CodeBlock size="sm">
            <CodeBlockHeader>
              <CodeBlockTitle>DSN · web-shop</CodeBlockTitle>
              <CodeBlockActions>
                <CodeBlockCopyButton value={dsn} />
              </CodeBlockActions>
            </CodeBlockHeader>
            <CodeBlockContent>{dsn}</CodeBlockContent>
          </CodeBlock>
          <CodeBlock size="sm">
            <CodeBlockHeader>
              <CodeBlockTitle>JavaScript / React</CodeBlockTitle>
              <CodeBlockActions>
                <CodeBlockCopyButton value={snippet} />
              </CodeBlockActions>
            </CodeBlockHeader>
            <CodeBlockContent>{snippet}</CodeBlockContent>
          </CodeBlock>
        </CardContent>
        <Separator />
        <CardFooter className="justify-between">
          <Button variant="outline">Back</Button>
          <Button>Next: send a test error</Button>
        </CardFooter>
      </Card>
    </div>
  )
}
