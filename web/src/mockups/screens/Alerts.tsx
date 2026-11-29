import { PlusIcon } from "lucide-react"

import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemTitle,
} from "@/components/ui/item"
import { Switch } from "@/components/ui/switch"
import { PageHeader } from "../bits"
import { alertRules } from "../data"

export function AlertsScreen() {
  return (
    <>
      <PageHeader
        title="Alert rules"
        description="When something happens, decide who hears about it and where."
      >
        <Button size="sm">
          <PlusIcon /> New rule
        </Button>
      </PageHeader>
      <ItemGroup className="gap-3">
        {alertRules.map((r) => (
          <Item key={r.name} variant="outline">
            <ItemContent>
              <ItemTitle>{r.name}</ItemTitle>
              <ItemDescription>
                {r.when} · {r.filter} · last fired {r.fired}
              </ItemDescription>
              <div className="mt-2 flex flex-wrap gap-1.5">
                {r.to.map((t) => (
                  <Badge key={t} variant="secondary">
                    {t}
                  </Badge>
                ))}
                <Badge variant="outline">
                  max 1 alert per issue per 30 min
                </Badge>
              </div>
            </ItemContent>
            <ItemActions>
              <Button variant="ghost" size="sm">
                Edit
              </Button>
              <Switch
                defaultChecked={r.enabled}
                aria-label={`Enable ${r.name}`}
              />
            </ItemActions>
          </Item>
        ))}
      </ItemGroup>
    </>
  )
}
