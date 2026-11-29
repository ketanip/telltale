import { ConstructionIcon } from "lucide-react"

import { basePath } from "@/lib/api-client"
import { PageHeader } from "@/components/app/page-header"
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty"

// Route stubs for the screens task 6.3 builds next. The approved mockup is at /mockups#/<name>.
export function StubPage({ title, mockup }: { title: string; mockup: string }) {
  return (
    <>
      <PageHeader title={title} />
      <Empty className="border">
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <ConstructionIcon />
          </EmptyMedia>
          <EmptyTitle>{title} is coming next</EmptyTitle>
          <EmptyDescription>
            The screen is designed (see the mockup) and its API is ready. It is
            not wired up yet.{" "}
            <a href={`${basePath}/mockups#/${mockup}`} className="underline">
              Open the mockup
            </a>
            .
          </EmptyDescription>
        </EmptyHeader>
      </Empty>
    </>
  )
}
